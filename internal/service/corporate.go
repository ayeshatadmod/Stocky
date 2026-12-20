package service

import (
	"context"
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

// CorporateActionResult is what we tell the caller after applying (or re-seeing) an action.
type CorporateActionResult struct {
	ActionKey     string `json:"action_key"`
	Type          string `json:"type"`
	Symbol        string `json:"symbol"`
	UsersAffected int    `json:"users_affected"`
	Duplicate     bool   `json:"duplicate"`
}

// ApplyCorporateAction handles a stock split, a merger or a delisting. It's safe to send twice:
// the action_key makes sure it only ever happens once.
//
// We never edit anyone's old rewards. Instead each affected user gets a new "corporate action"
// event, so the history stays honest and holdings are always just the sum of events.
func (s *Service) ApplyCorporateAction(ctx context.Context, in models.CorporateActionRequest) (*CorporateActionResult, error) {
	in.Type = strings.ToUpper(in.Type)
	in.Symbol = strings.ToUpper(in.Symbol)
	in.NewSymbol = strings.ToUpper(in.NewSymbol)

	effective := time.Now()
	if in.EffectiveAt != nil {
		effective = *in.EffectiveAt
	}
	if effective.After(time.Now().Add(clockSkew)) {
		return nil, badInput("effective_at can't be in the future, apply the action on the day it takes effect")
	}

	// work out how many new shares each old share becomes (1:2 split means ratio = 2)
	var ratio decimal.Decimal
	switch in.Type {
	case "SPLIT", "MERGER":
		if in.RatioNew == nil || in.RatioOld == nil || !in.RatioNew.IsPositive() || !in.RatioOld.IsPositive() {
			return nil, badInput("ratio_new and ratio_old must both be positive (a 1:2 split is ratio_old=1, ratio_new=2)")
		}
		ratio = in.RatioNew.Div(*in.RatioOld)
		if in.Type == "MERGER" && (in.NewSymbol == "" || in.NewSymbol == in.Symbol) {
			return nil, badInput("a MERGER needs a new_symbol that is different from symbol")
		}
	case "DELISTING":
		if in.FinalPrice == nil || in.FinalPrice.IsNegative() {
			return nil, badInput("a DELISTING needs final_price, the rupees per share holders are credited with")
		}
	default:
		return nil, badInput("type must be SPLIT, MERGER or DELISTING")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// record the action first. If the key already exists, we've done this one before.
	var newSymbol any
	if in.NewSymbol != "" {
		newSymbol = in.NewSymbol
	}
	var actionID int64
	err = tx.QueryRow(ctx, `INSERT INTO corporate_actions
		(action_key, type, symbol, new_symbol, ratio_new, ratio_old, final_price, effective_at)
		VALUES ($1,$2,$3,$4,$5::numeric,$6::numeric,$7::numeric,$8)
		ON CONFLICT (action_key) DO NOTHING RETURNING id`,
		in.ActionKey, in.Type, in.Symbol, newSymbol,
		optional(in.RatioNew), optional(in.RatioOld), optional(in.FinalPrice), effective).Scan(&actionID)
	if errors.Is(err, pgx.ErrNoRows) {
		var affected int
		if err := s.pool.QueryRow(ctx, `SELECT users_affected FROM corporate_actions WHERE action_key=$1`, in.ActionKey).Scan(&affected); err != nil {
			return nil, err
		}
		return &CorporateActionResult{in.ActionKey, in.Type, in.Symbol, affected, true}, nil
	}
	if err != nil {
		if strings.Contains(err.Error(), "foreign key") {
			return nil, newErr(http.StatusUnprocessableEntity, "UNKNOWN_SYMBOL", "symbol or new_symbol isn't a supported stock")
		}
		return nil, err
	}

	// splits and mergers change how many shares every holder has
	affected := 0
	if in.Type != "DELISTING" {
		rows, err := tx.Query(ctx, `SELECT user_id, SUM(quantity)::text FROM reward_events
			WHERE symbol=$1 AND rewarded_at <= $2 GROUP BY user_id HAVING SUM(quantity) <> 0`, in.Symbol, effective)
		if err != nil {
			return nil, err
		}
		type holder struct {
			user string
			qty  decimal.Decimal
		}
		var holders []holder
		for rows.Next() {
			var user, qty string
			if err := rows.Scan(&user, &qty); err != nil {
				rows.Close()
				return nil, err
			}
			holders = append(holders, holder{user, dec(qty)})
		}
		rows.Close()

		for _, h := range holders {
			// anything finer than 6 decimals is rounded off, we don't pay out dust
			newQty := h.qty.Mul(ratio).RoundBank(6)
			if in.Type == "SPLIT" {
				// same stock, just more (or fewer) shares: book the difference
				if err := s.corporateEvent(ctx, tx, in.ActionKey, h.user, in.Symbol, newQty.Sub(h.qty), effective); err != nil {
					return nil, err
				}
			} else {
				// merger: old stock goes to zero, new stock appears at the agreed ratio
				if err := s.corporateEvent(ctx, tx, in.ActionKey, h.user, in.Symbol, h.qty.Neg(), effective); err != nil {
					return nil, err
				}
				if err := s.corporateEvent(ctx, tx, in.ActionKey, h.user, in.NewSymbol, newQty, effective); err != nil {
					return nil, err
				}
			}
			affected++
		}
	}

	// update the stock itself
	switch in.Type {
	case "DELISTING":
		// holders keep their shares, valued at the frozen final price from now on
		_, err = tx.Exec(ctx, `UPDATE stocks SET status='DELISTED', delisted_price=$2::numeric WHERE symbol=$1`, in.Symbol, in.FinalPrice.StringFixed(4))
	case "MERGER":
		_, err = tx.Exec(ctx, `UPDATE stocks SET status='DELISTED' WHERE symbol=$1`, in.Symbol)
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE corporate_actions SET users_affected=$2 WHERE id=$1`, actionID, affected); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	// after a split the price per share drops, so tell the price feed and fetch a fresh price
	if in.Type == "SPLIT" {
		s.prices.Rebase(in.Symbol, decimal.NewFromInt(1).Div(ratio))
		if err := s.prices.Refresh(ctx, in.Symbol); err != nil {
			s.log.WithError(err).Warn("couldn't refresh the price after the split, the next hourly refresh will fix it")
		}
	}
	s.log.WithField("action_key", in.ActionKey).Infof("%s on %s applied to %d users", in.Type, in.Symbol, affected)
	return &CorporateActionResult{in.ActionKey, in.Type, in.Symbol, affected, false}, nil
}

// corporateEvent saves one user's share change from a corporate action, plus its ledger entry.
func (s *Service) corporateEvent(ctx context.Context, tx pgx.Tx, actionKey, user, symbol string, change decimal.Decimal, at time.Time) error {
	if change.IsZero() {
		return nil
	}
	// building the id from action + user + symbol is what stops a re-run from doubling anyone's shares
	eventID := fmt.Sprintf("corp:%s:%s:%s", actionKey, user, symbol)
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO reward_events
		(event_id, kind, user_id, symbol, quantity, reason, request_hash, rewarded_at)
		VALUES ($1,'CORPORATE_ACTION',$2,$3,$4::numeric,$5,$6,$7) RETURNING id`,
		eventID, user, symbol, change.StringFixed(6), "corporate action "+actionKey, requestHash(eventID), at).Scan(&id); err != nil {
		return err
	}
	return ledger.Post(ctx, tx, id, user, "Corporate action "+actionKey+" on "+symbol, ledger.CorporateLines(user, symbol, change))
}

// optional turns a nil decimal into NULL for the database.
func optional(d *decimal.Decimal) any {
	if d == nil {
		return nil
	}
	return d.StringFixed(6)
}
