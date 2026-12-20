// Package pricing fetches, stores and serves stock prices.
package pricing

import (
	"context"

	"github.com/shopspring/decimal"
)

// Provider is the external price API. To use a real NSE/BSE feed later,
// implement this one method and nothing else needs to change.
type Provider interface {
	GetPrice(ctx context.Context, symbol string) (decimal.Decimal, error)
}

// Scaler is optional: providers that can rebase a price after a stock split.
type Scaler interface {
	ScalePrice(symbol string, factor decimal.Decimal)
}
