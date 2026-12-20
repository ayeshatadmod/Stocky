package pricing

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/sirupsen/logrus"
)

var (
	ErrUnknownSymbol = errors.New("unknown symbol")
	ErrNoPrice       = errors.New("no price available")
)

// Info is a price plus how trustworthy it is.
type Info struct {
	Symbol   string
	Price    decimal.Decimal
	AsOf     time.Time
	Stale    bool // older than staleAfter, meaning the provider has been failing
	Delisted bool // price is the frozen delisting price
}

type Service struct {
	pool       *pgxpool.Pool
	provider   Provider
	staleAfter time.Duration
	log        *logrus.Logger
}

func NewService(pool *pgxpool.Pool, p Provider, staleAfter time.Duration, log *logrus.Logger) *Service {
	return &Service{pool: pool, provider: p, staleAfter: staleAfter, log: log}
}

// RefreshAll fetches a price for every ACTIVE stock and stores it.
// If one fails, its previous price stays, and reads will flag it stale.
func (s *Service) RefreshAll(ctx context.Context) (ok, failed int) {
	rows, err := s.pool.Query(ctx, `SELECT symbol FROM stocks WHERE status='ACTIVE' ORDER BY symbol`)
	if err != nil {
		s.log.WithError(err).Error("price refresh: list stocks")
		return 0, 0
	}
	var symbols []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err == nil {
			symbols = append(symbols, sym)
		}
	}
	rows.Close()

	for _, sym := range symbols {
		if _, err := s.fetchAndStore(ctx, sym); err != nil {
			failed++
			s.log.WithError(err).WithField("symbol", sym).Warn("price refresh failed; keeping last known price")
			continue
		}
		ok++
	}
	s.log.WithFields(logrus.Fields{"ok": ok, "failed": failed}).Info("price refresh complete")
	return ok, failed
}

// fetchAndStore asks the provider (3 tries with a growing pause) and saves the price.
func (s *Service) fetchAndStore(ctx context.Context, symbol string) (decimal.Decimal, error) {
	var (
		price decimal.Decimal
		err   error
	)
	for attempt := 1; attempt <= 3; attempt++ {
		if price, err = s.provider.GetPrice(ctx, symbol); err == nil && price.IsPositive() {
			break
		}
		if err == nil {
			err = errors.New("provider returned a non-positive price")
		}
		select {
		case <-ctx.Done():
			return decimal.Zero, ctx.Err()
		case <-time.After(time.Duration(attempt) * 150 * time.Millisecond):
		}
	}
	if err != nil {
		return decimal.Zero, err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO stock_prices(symbol, price_inr) VALUES ($1, $2::numeric)`, symbol, price.StringFixed(4))
	return price, err
}

// Latest returns the best known price for a symbol:
//   - DELISTED stocks use their frozen final price (never stale).
//   - Otherwise the newest stored price, with Stale=true if it is too old.
//   - If nothing is stored yet, try one live fetch; if that fails: ErrNoPrice.
func (s *Service) Latest(ctx context.Context, symbol string) (Info, error) {
	var status string
	var delisted *string
	err := s.pool.QueryRow(ctx, `SELECT status, delisted_price::text FROM stocks WHERE symbol=$1`, symbol).Scan(&status, &delisted)
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrUnknownSymbol
	}
	if err != nil {
		return Info{}, err
	}
	if status == "DELISTED" && delisted != nil {
		p, _ := decimal.NewFromString(*delisted)
		return Info{Symbol: symbol, Price: p, AsOf: time.Now(), Delisted: true}, nil
	}

	var ptxt string
	var at time.Time
	err = s.pool.QueryRow(ctx, `SELECT price_inr::text, fetched_at FROM stock_prices
		WHERE symbol=$1 ORDER BY fetched_at DESC LIMIT 1`, symbol).Scan(&ptxt, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		if status == "DELISTED" {
			return Info{Symbol: symbol, Delisted: true}, ErrNoPrice
		}
		p, ferr := s.fetchAndStore(ctx, symbol)
		if ferr != nil {
			return Info{}, ErrNoPrice
		}
		return Info{Symbol: symbol, Price: p, AsOf: time.Now()}, nil
	}
	if err != nil {
		return Info{}, err
	}
	p, _ := decimal.NewFromString(ptxt)
	return Info{Symbol: symbol, Price: p, AsOf: at, Stale: time.Since(at) > s.staleAfter, Delisted: status == "DELISTED"}, nil
}

// Rebase tells the provider a split happened (does nothing for providers that can't).
func (s *Service) Rebase(symbol string, factor decimal.Decimal) {
	if sc, ok := s.provider.(Scaler); ok {
		sc.ScalePrice(symbol, factor)
	}
}

// Refresh fetches one symbol now (used after a split).
func (s *Service) Refresh(ctx context.Context, symbol string) error {
	_, err := s.fetchAndStore(ctx, symbol)
	return err
}
