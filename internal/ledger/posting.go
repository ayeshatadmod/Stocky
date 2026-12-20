package ledger

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

type Direction string

const (
	Debit  Direction = "DEBIT"
	Credit Direction = "CREDIT"
)

const (
	UnitStock = "STOCK" // a line that counts shares
	UnitINR   = "INR"   // a line that counts rupees
)

// Line is one side of an entry. A STOCK line uses Symbol and Qty, an INR line uses INR.
type Line struct {
	Account string
	Dir     Direction
	Unit    string
	Symbol  string
	Qty     decimal.Decimal
	INR     decimal.Decimal
}

// UserHoldingsCode is the name of the account that tracks the shares we hold for one user.
func UserHoldingsCode(userID string) string { return "USER:" + userID + ":HOLDINGS" }

func stockLine(account string, d Direction, symbol string, qty decimal.Decimal) Line {
	return Line{Account: account, Dir: d, Unit: UnitStock, Symbol: symbol, Qty: qty}
}

func inrLine(account string, d Direction, amount decimal.Decimal) Line {
	return Line{Account: account, Dir: d, Unit: UnitINR, INR: amount}
}

// RewardLines is what we book when Stocky buys `qty` shares and hands them to a user.
//
// Shares:  debit the user's holdings, credit the exchange clearing account.
// Rupees:  debit the share cost and each fee, credit the company bank for the total.
func RewardLines(userID, symbol string, qty, gross decimal.Decimal, f Fees) []Line {
	lines := []Line{
		stockLine(UserHoldingsCode(userID), Debit, symbol, qty),
		stockLine("EXCHANGE_CLEARING", Credit, symbol, qty),
	}
	// A zero amount can't be stored (the table requires > 0), so skip those lines.
	addCost := func(account string, amount decimal.Decimal) {
		if amount.IsPositive() {
			lines = append(lines, inrLine(account, Debit, amount))
		}
	}
	addCost("STOCK_PURCHASE_COST", gross)
	addCost("FEES_BROKERAGE", f.Brokerage)
	addCost("FEES_STT", f.STT)
	addCost("FEES_EXCHANGE", f.Exchange)
	addCost("FEES_GST", f.GST)
	if total := gross.Add(f.Total()); total.IsPositive() {
		lines = append(lines, inrLine("BANK_INR", Credit, total))
	}
	return lines
}

// AdjustmentLines is a refund: the shares go back to the company and we sell them
// back at the original price. The fees we already paid are gone for good, we don't get those back.
func AdjustmentLines(userID, symbol string, qty, gross decimal.Decimal) []Line {
	lines := []Line{
		stockLine(UserHoldingsCode(userID), Credit, symbol, qty),
		stockLine("EXCHANGE_CLEARING", Debit, symbol, qty),
	}
	if gross.IsPositive() {
		lines = append(lines,
			inrLine("BANK_INR", Debit, gross),
			inrLine("STOCK_PURCHASE_COST", Credit, gross))
	}
	return lines
}

// CorporateLines books a change in share count from a split or merger.
// `delta` can be positive (user gets more shares) or negative (user loses some).
func CorporateLines(userID, symbol string, delta decimal.Decimal) []Line {
	if delta.IsPositive() {
		return []Line{
			stockLine(UserHoldingsCode(userID), Debit, symbol, delta),
			stockLine("CORPORATE_ACTION_CLEARING", Credit, symbol, delta),
		}
	}
	qty := delta.Abs()
	return []Line{
		stockLine(UserHoldingsCode(userID), Credit, symbol, qty),
		stockLine("CORPORATE_ACTION_CLEARING", Debit, symbol, qty),
	}
}

// Validate is the double-entry rule: debits must equal credits, separately for rupees
// and for each stock symbol. The database checks this again with a trigger, as a safety net.
func Validate(lines []Line) error {
	if len(lines) == 0 {
		return fmt.Errorf("nothing to post")
	}
	totals := map[string]decimal.Decimal{}
	for _, l := range lines {
		amount, key := l.INR, UnitINR
		if l.Unit == UnitStock {
			amount, key = l.Qty, UnitStock+":"+l.Symbol
		}
		if !amount.IsPositive() {
			return fmt.Errorf("line on %s has a zero or negative amount", l.Account)
		}
		if l.Dir == Credit {
			amount = amount.Neg()
		}
		totals[key] = totals[key].Add(amount)
	}
	for key, diff := range totals {
		if !diff.IsZero() {
			return fmt.Errorf("entry doesn't balance for %s, off by %s", key, diff)
		}
	}
	return nil
}

// Post saves one balanced entry to the database. Run it inside the same transaction
// as the reward itself, so either both are saved or neither is.
func Post(ctx context.Context, tx pgx.Tx, rewardEventID int64, userID, description string, lines []Line) error {
	if err := Validate(lines); err != nil {
		return err
	}
	// The user's holdings account is created the first time we need it.
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_accounts(code, name, type, owner_user_id)
		VALUES ($1, $2, 'LIABILITY', $3) ON CONFLICT (code) DO NOTHING`,
		UserHoldingsCode(userID), "Shares held for user "+userID, userID); err != nil {
		return err
	}
	var txnID int64
	if err := tx.QueryRow(ctx, `INSERT INTO ledger_transactions(reward_event_id, description)
		VALUES ($1, $2) RETURNING id`, rewardEventID, description).Scan(&txnID); err != nil {
		return err
	}
	for _, l := range lines {
		// Share lines fill symbol + stock_qty, rupee lines fill inr_amount, the rest stays NULL.
		var symbol, qty, inr any
		if l.Unit == UnitStock {
			symbol, qty = l.Symbol, l.Qty.StringFixed(6)
		} else {
			inr = l.INR.StringFixed(4)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ledger_lines(txn_id, account_id, direction, unit, symbol, stock_qty, inr_amount)
			VALUES ($1, (SELECT id FROM ledger_accounts WHERE code=$2), $3, $4, $5, $6::numeric, $7::numeric)`,
			txnID, l.Account, string(l.Dir), l.Unit, symbol, qty, inr); err != nil {
			return fmt.Errorf("ledger line for %s: %w", l.Account, err)
		}
	}
	return nil
}
