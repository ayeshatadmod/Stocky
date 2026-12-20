// Package service is where the business rules live: rewards, refunds, valuation, splits.
package service

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/sirupsen/logrus"

	"Stocky/internal/ledger"
	"Stocky/internal/pricing"
)

// Service bundles everything the business logic needs, so handlers only call its methods.
type Service struct {
	pool   *pgxpool.Pool
	prices *pricing.Service
	fees   ledger.FeeModel
	loc    *time.Location
	log    *logrus.Logger
}

func New(pool *pgxpool.Pool, prices *pricing.Service, fees ledger.FeeModel, loc *time.Location, log *logrus.Logger) *Service {
	return &Service{pool: pool, prices: prices, fees: fees, loc: loc, log: log}
}

// Error is an error we want to show the client: an HTTP status plus a short stable code.
// Anything that is NOT this type is treated as an unexpected server error.
type Error struct {
	Status int
	Code   string
	Msg    string
}

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

func newErr(status int, code, msg string) *Error { return &Error{status, code, msg} }

// badInput is the common "your request is wrong" error.
func badInput(msg string) *Error {
	return newErr(http.StatusUnprocessableEntity, "INVALID_INPUT", msg)
}

// mapPriceErr turns pricing problems into friendly API errors.
func mapPriceErr(err error) error {
	switch {
	case errors.Is(err, pricing.ErrUnknownSymbol):
		return newErr(http.StatusUnprocessableEntity, "UNKNOWN_SYMBOL", "that symbol isn't a supported stock")
	case errors.Is(err, pricing.ErrNoPrice):
		return newErr(http.StatusServiceUnavailable, "PRICE_UNAVAILABLE", "we have no price for this stock and the price service is down, please retry later")
	}
	return err
}

// dec turns the text Postgres gives us into a decimal. (We always read numbers as text
// so nothing ever passes through a float on the way.)
func dec(s string) decimal.Decimal {
	d, _ := decimal.NewFromString(s)
	return d
}

// decPtr is the same, for columns that can be NULL.
func decPtr(s *string) *decimal.Decimal {
	if s == nil {
		return nil
	}
	d := dec(*s)
	return &d
}

var (
	maxQty    = decimal.NewFromInt(1_000_000)
	minQty    = decimal.New(1, -6) // 0.000001, the smallest share fraction we support
	clockSkew = 5 * time.Minute    // how far into the future a timestamp may be (clocks are never perfect)
)

// dayStart gives midnight of the given moment's day in the business timezone (IST by default).
// That's what "today" means everywhere in the app.
func (s *Service) dayStart(t time.Time) time.Time {
	t = t.In(s.loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, s.loc)
}
