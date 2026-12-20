package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"Stocky/internal/ledger"
	"Stocky/internal/models"
)

// the columns we always read for an event, in the order scanEvent expects them
const eventCols = `id, event_id, kind, user_id, symbol, quantity::text, unit_price_inr::text,
	price_stale, reason, ref_event_id, request_hash, rewarded_at, created_at`

// storedEvent is an event plus its request hash (the hash never goes out to clients).
type storedEvent struct {
	models.RewardEvent
	hash string
}

func scanEvent(row pgx.Row) (*storedEvent, error) {
	var (
		e      storedEvent
		qty    string
		price  *string
		reason *string
	)
	err := row.Scan(&e.ID, &e.EventID, &e.Kind, &e.UserID, &e.Symbol, &qty, &price,
		&e.PriceStale, &reason, &e.RefEventID, &e.hash, &e.RewardedAt, &e.CreatedAt)
	if err != nil {
		return nil, err
	}
	e.Quantity = dec(qty)
	e.UnitPriceINR = decPtr(price)
	if reason != nil {
		e.Reason = *reason
	}
	return &e, nil
}

// eventByKey finds an event by its idempotency key. It works with both the pool and a
// transaction. Returns nil (and no error) when there simply isn't one.
func (s *Service) eventByKey(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key string) (*storedEvent, error) {
	e, err := scanEvent(q.QueryRow(ctx, `SELECT `+eventCols+` FROM reward_events WHERE event_id=$1`, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return e, err
}

// requestHash is a fingerprint of a request. If the same event_id comes back with a
// different fingerprint, someone is reusing an id for a different reward, and we say no.
func requestHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

// CreateReward records a reward and its ledger entries in one go.
// Sending the exact same request again is harmless: we return the original and mark duplicate=true.
// Sending the same event_id with different details is a 409 conflict.
func (s *Service) CreateReward(ctx context.Context, in models.RewardRequest) (*models.RewardEvent, bool, error) {
	// ---- 1. tidy and check the input ----
	in.UserID = strings.TrimSpace(in.UserID)
	in.Symbol = strings.ToUpper(strings.TrimSpace(in.Symbol))
	in.EventID = strings.TrimSpace(in.EventID)
	switch {
	case in.UserID == "":
		return nil, false, badInput("user_id is required")
	case in.EventID == "":
		return nil, false, badInput("event_id is required (or send an Idempotency-Key header), it's what makes retries safe")
	case in.Quantity.LessThan(minQty) || in.Quantity.GreaterThan(maxQty):
		return nil, false, badInput("quantity must be between 0.000001 and 1000000")
	case in.Quantity.Exponent() < -6:
		return nil, false, badInput("quantity can have at most 6 decimal places")
	}
	now := time.Now()
	rewardedAt, givenAt := now, ""
	if in.RewardedAt != nil {
		rewardedAt = *in.RewardedAt
		givenAt = rewardedAt.UTC().Format(time.RFC3339Nano)
		if rewardedAt.After(now.Add(clockSkew)) {
			return nil, false, badInput("rewarded_at can't be in the future")
		}
	}
	hash := requestHash(in.UserID, in.Symbol, in.Quantity.String(), givenAt, in.Reason)

	// ---- 2. have we seen this event_id before? ----
	if existing, err := s.eventByKey(ctx, s.pool, in.EventID); err != nil {
		return nil, false, err
	} else if existing != nil {
		return s.replay(existing, hash)
	}

	// ---- 3. what does this stock cost right now? ----
	info, err := s.prices.Latest(ctx, in.Symbol)
	if err != nil {
		return nil, false, mapPriceErr(err)
	}
	if info.Delisted {
		return nil, false, newErr(http.StatusUnprocessableEntity, "SYMBOL_DELISTED", in.Symbol+" is delisted, we can't reward it any more")
	}
	gross := ledger.Round4(in.Quantity.Mul(info.Price))
	fees := s.fees.Compute(gross)

	// ---- 4. save everything in ONE transaction: all or nonE----
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck  (does nothing once we commit)

	if _, err := tx.Exec(ctx, `INSERT INTO users(id) VALUES ($1) ON CONFLICT DO NOTHING`, in.UserID); err != nil {
		return nil, false, err
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO reward_events
		(event_id, kind, user_id, symbol, quantity, unit_price_inr, price_stale, reason, request_hash, rewarded_at)
		VALUES ($1,'REWARD',$2,$3,$4::numeric,$5::numeric,$6,NULLIF($7,''),$8,$9)
		ON CONFLICT (event_id) DO NOTHING RETURNING id`,
		in.EventID, in.UserID, in.Symbol, in.Quantity.StringFixed(6), info.Price.StringFixed(4),
		info.Stale, in.Reason, hash, rewardedAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Two identical requests arrived at the same moment and the other one won.
		// Nothing was inserted by us, so just read what the winner saved.
		_ = tx.Rollback(ctx)
		existing, e2 := s.eventByKey(ctx, s.pool, in.EventID)
		if e2 != nil || existing == nil {
			return nil, false, fmt.Errorf("event disappeared after a conflict: %v", e2)
		}
		return s.replay(existing, hash)
	}
	if err != nil {
		return nil, false, err
	}

	desc := fmt.Sprintf("Reward %s x %s @ %s for %s", in.Quantity.String(), in.Symbol, info.Price.String(), in.UserID)
	if err := ledger.Post(ctx, tx, id, in.UserID, desc, ledger.RewardLines(in.UserID, in.Symbol, in.Quantity, gross, fees)); err != nil {
		return nil, false, err
	}
	saved, err := scanEvent(tx.QueryRow(ctx, `SELECT `+eventCols+` FROM reward_events WHERE id=$1`, id))
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	s.log.WithField("event_id", in.EventID).Info("reward recorded")
	return &saved.RewardEvent, false, nil
}

// replay decides what to do with an event_id we've already stored.
func (s *Service) replay(existing *storedEvent, hash string) (*models.RewardEvent, bool, error) {
	if existing.hash != hash {
		return nil, false, newErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "that event_id was already used for a different reward")
	}
	return &existing.RewardEvent, true, nil
}

// ReverseReward refunds a reward, fully or partly. We never edit or delete the original:
// we add a new negative "ADJUSTMENT" event and book the opposite ledger entries.
func (s *Service) ReverseReward(ctx context.Context, originalEventID string, in models.ReverseRequest) (*models.RewardEvent, bool, error) {
	if in.AdjustmentID == "" {
		in.AdjustmentID = "adj-" + requestHash(originalEventID, time.Now().String())[:16]
	}
	wanted := ""
	if in.Quantity != nil {
		if !in.Quantity.IsPositive() || in.Quantity.Exponent() < -6 {
			return nil, false, badInput("quantity must be positive, with at most 6 decimal places")
		}
		wanted = in.Quantity.String()
	}
	hash := requestHash("REVERSE", originalEventID, wanted, in.Reason)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// FOR UPDATE locks the original row, so two refunds of the same reward queue up
	// instead of both thinking there's enough left to refund.
	orig, err := scanEvent(tx.QueryRow(ctx, `SELECT `+eventCols+` FROM reward_events
		WHERE event_id=$1 AND kind='REWARD' FOR UPDATE`, originalEventID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, newErr(http.StatusNotFound, "REWARD_NOT_FOUND", "there's no reward with that event_id")
	}
	if err != nil {
		return nil, false, err
	}

	// same refund sent twice? give back the first one
	if existing, err := s.eventByKey(ctx, tx, in.AdjustmentID); err != nil {
		return nil, false, err
	} else if existing != nil {
		if existing.hash != hash || existing.RefEventID == nil || *existing.RefEventID != orig.ID {
			return nil, false, newErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "that adjustment_id was already used for a different refund")
		}
		return &existing.RewardEvent, true, nil
	}

	// how much of this reward can still be refunded?
	var refunded string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(-SUM(quantity),0)::text FROM reward_events
		WHERE ref_event_id=$1 AND kind='ADJUSTMENT'`, orig.ID).Scan(&refunded); err != nil {
		return nil, false, err
	}
	remaining := orig.Quantity.Sub(dec(refunded))
	qty := remaining
	if in.Quantity != nil {
		qty = *in.Quantity
	}
	if !qty.IsPositive() || qty.GreaterThan(remaining) {
		return nil, false, newErr(http.StatusUnprocessableEntity, "NOTHING_TO_REVERSE",
			fmt.Sprintf("only %s of %s can still be refunded", remaining.String(), orig.Symbol))
	}

	// the user must still hold that many shares (they might have been merged or refunded already)
	var held string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(quantity),0)::text FROM reward_events
		WHERE user_id=$1 AND symbol=$2`, orig.UserID, orig.Symbol).Scan(&held); err != nil {
		return nil, false, err
	}
	if dec(held).LessThan(qty) {
		return nil, false, newErr(http.StatusUnprocessableEntity, "INSUFFICIENT_HOLDINGS", "the user no longer holds enough shares to refund")
	}

	// we sell the shares back at the price we originally paid
	unit := decimal.Zero
	if orig.UnitPriceINR != nil {
		unit = *orig.UnitPriceINR
	}
	gross := ledger.Round4(qty.Mul(unit))

	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO reward_events
		(event_id, kind, user_id, symbol, quantity, unit_price_inr, price_stale, reason, ref_event_id, request_hash, rewarded_at)
		VALUES ($1,'ADJUSTMENT',$2,$3,$4::numeric,$5::numeric,false,NULLIF($6,''),$7,$8,now()) RETURNING id`,
		in.AdjustmentID, orig.UserID, orig.Symbol, qty.Neg().StringFixed(6), unit.StringFixed(4),
		in.Reason, orig.ID, hash).Scan(&id); err != nil {
		return nil, false, err
	}
	desc := fmt.Sprintf("Refund %s x %s of reward %s", qty.String(), orig.Symbol, originalEventID)
	if err := ledger.Post(ctx, tx, id, orig.UserID, desc, ledger.AdjustmentLines(orig.UserID, orig.Symbol, qty, gross)); err != nil {
		return nil, false, err
	}
	saved, err := scanEvent(tx.QueryRow(ctx, `SELECT `+eventCols+` FROM reward_events WHERE id=$1`, id))
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	s.log.WithFields(map[string]any{"adjustment_id": in.AdjustmentID, "original": originalEventID}).Info("reward reversed")
	return &saved.RewardEvent, false, nil
}
