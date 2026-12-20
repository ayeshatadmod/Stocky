// Package ledger holds the money rules: what fees we pay and how entries are booked.
package ledger

import "github.com/shopspring/decimal"

var hundred = decimal.NewFromInt(100)

// FeeModel is the set of percentages Stocky pays when it buys shares for a user.
// The user never sees any of this, it only lands in the company's own books.
type FeeModel struct {
	BrokeragePct decimal.Decimal
	STTPct       decimal.Decimal // securities transaction tax
	ExchangePct  decimal.Decimal // exchange + SEBI + stamp charges, lumped together to keep things simple
	GSTPct       decimal.Decimal // charged on top of brokerage + exchange charges
}

// Fees is the result of applying the model to one purchase.
type Fees struct {
	Brokerage, STT, Exchange, GST decimal.Decimal
}

// Total is everything the company paid in fees for the purchase.
func (f Fees) Total() decimal.Decimal {
	return f.Brokerage.Add(f.STT).Add(f.Exchange).Add(f.GST)
}

// Round4 is our one and only rounding rule for rupees: 4 decimal places,
// banker's rounding (a tie goes to the even digit, so we don't drift up over millions of rows).
// Every INR amount in the app goes through this, so the numbers always agree.
func Round4(d decimal.Decimal) decimal.Decimal { return d.RoundBank(4) }

// Compute works out each fee on a purchase worth `gross` rupees.
// Each fee is rounded on its own so the ledger lines add up exactly to the total paid.
func (m FeeModel) Compute(gross decimal.Decimal) Fees {
	pct := func(rate, base decimal.Decimal) decimal.Decimal {
		return Round4(base.Mul(rate).Div(hundred))
	}
	brokerage := pct(m.BrokeragePct, gross)
	exchange := pct(m.ExchangePct, gross)
	return Fees{
		Brokerage: brokerage,
		STT:       pct(m.STTPct, gross),
		Exchange:  exchange,
		GST:       pct(m.GSTPct, brokerage.Add(exchange)), // GST applies on the charges, not the share price
	}
}
