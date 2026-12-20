package service

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/shopspring/decimal"

	"Stocky/internal/ledger"
	"Stocky/internal/models"
	"Stocky/internal/pricing"
)

// requireUser makes sure we know this user, so a typo in the URL gives a clear 404.
func (s *Service) requireUser(ctx context.Context, userID string) error {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id=$1)`, userID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return newErr(http.StatusNotFound, "USER_NOT_FOUND", "no rewards recorded for this user")
	}
	return nil
}

// TodayStocks lists the rewards given today (in the business timezone, IST by default),
// along with how much of each has been refunded.
func (s *Service) TodayStocks(ctx context.Context, userID string) (*models.TodayResponse, error) {
	if err := s.requireUser(ctx, userID); err != nil {
		return nil, err
	}
	start := s.dayStart(time.Now())
	rows, err := s.pool.Query(ctx, `
		SELECT r.event_id, r.symbol, r.quantity::text, COALESCE(r.reason,''), r.rewarded_at,
		       COALESCE((SELECT -SUM(a.quantity) FROM reward_events a
		                 WHERE a.ref_event_id=r.id AND a.kind='ADJUSTMENT'),0)::text
		FROM reward_events r
		WHERE r.user_id=$1 AND r.kind='REWARD' AND r.rewarded_at >= $2 AND r.rewarded_at < $3
		ORDER BY r.rewarded_at, r.id`, userID, start, start.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := &models.TodayResponse{UserID: userID, Date: start.Format("2006-01-02"), Rewards: []models.TodayReward{}}
	for rows.Next() {
		var r models.TodayReward
		var qty, refunded string
		if err := rows.Scan(&r.EventID, &r.Symbol, &qty, &r.Reason, &r.RewardedAt, &refunded); err != nil {
			return nil, err
		}
		r.Quantity, r.RefundedQuantity = dec(qty), dec(refunded)
		r.NetQuantity = r.Quantity.Sub(r.RefundedQuantity)
		out.Rewards = append(out.Rewards, r)
	}
	return out, rows.Err()
}

// Portfolio shows what the user holds right now, valued at the latest prices.
// Each stock's value is rounded first, and the total is the sum of those rounded values,
// so the numbers a client sees always add up exactly.
func (s *Service) Portfolio(ctx context.Context, userID string) (*models.PortfolioResponse, error) {
	if err := s.requireUser(ctx, userID); err != nil {
		return nil, err
	}
	// holdings = the sum of all events for each symbol (rewards minus refunds, plus splits)
	rows, err := s.pool.Query(ctx, `SELECT symbol, SUM(quantity)::text FROM reward_events
		WHERE user_id=$1 GROUP BY symbol HAVING SUM(quantity) <> 0 ORDER BY symbol`, userID)
	if err != nil {
		return nil, err
	}
	type position struct {
		symbol string
		qty    decimal.Decimal
	}
	var positions []position
	for rows.Next() {
		var symbol, qty string
		if err := rows.Scan(&symbol, &qty); err != nil {
			rows.Close()
			return nil, err
		}
		positions = append(positions, position{symbol, dec(qty)})
	}
	rows.Close()

	out := &models.PortfolioResponse{UserID: userID, Holdings: []models.Holding{}, TotalINRValue: decimal.Zero}
	for _, p := range positions {
		h := models.Holding{Symbol: p.symbol, Quantity: p.qty}
		info, err := s.prices.Latest(ctx, p.symbol)
		switch {
		case errors.Is(err, pricing.ErrNoPrice):
			// no price at all: say so honestly rather than inventing a number
			out.UnpricedSymbols = append(out.UnpricedSymbols, p.symbol)
		case err != nil:
			return nil, err
		default:
			value := ledger.Round4(p.qty.Mul(info.Price))
			price, asOf := info.Price, info.AsOf
			h.PriceINR, h.INRValue, h.PriceAsOf = &price, &value, &asOf
			h.PriceStale, h.Delisted = info.Stale, info.Delisted
			out.TotalINRValue = out.TotalINRValue.Add(value)
			out.PricesStale = out.PricesStale || info.Stale
		}
		out.Holdings = append(out.Holdings, h)
	}
	return out, nil
}

// Stats is today's net shares per stock, plus the current value of the whole portfolio.
func (s *Service) Stats(ctx context.Context, userID string) (*models.StatsResponse, error) {
	today, err := s.TodayStocks(ctx, userID)
	if err != nil {
		return nil, err
	}
	pf, err := s.Portfolio(ctx, userID)
	if err != nil {
		return nil, err
	}
	perSymbol := map[string]decimal.Decimal{}
	for _, r := range today.Rewards {
		perSymbol[r.Symbol] = perSymbol[r.Symbol].Add(r.NetQuantity)
	}
	list := make([]models.SymbolQty, 0, len(perSymbol))
	for symbol, qty := range perSymbol {
		list = append(list, models.SymbolQty{Symbol: symbol, Quantity: qty})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Symbol < list[j].Symbol })

	return &models.StatsResponse{
		UserID: userID, Date: today.Date, SharesRewardedToday: list,
		PortfolioINRValue: pf.TotalINRValue, PricesStale: pf.PricesStale, UnpricedSymbols: pf.UnpricedSymbols,
	}, nil
}

// Historical walks day by day, from the user's first event up to yesterday, and gives
// the rupee value of that day's rewards and of the whole portfolio at that day's closing price.
//
// "Closing price" is the last price saved that day. If a day has none, we carry the previous
// day's price forward. Before we ever saved a price, we use the price we actually paid.
func (s *Service) Historical(ctx context.Context, userID string) (*models.HistoricalResponse, error) {
	if err := s.requireUser(ctx, userID); err != nil {
		return nil, err
	}
	out := &models.HistoricalResponse{UserID: userID, Days: []models.HistoricalDay{}}

	// step 1: load all of this user's events, oldest first
	type event struct {
		symbol   string
		qty      decimal.Decimal
		paid     *decimal.Decimal // the price we paid, if there was one
		at       time.Time
		isReward bool
	}
	rows, err := s.pool.Query(ctx, `SELECT symbol, quantity::text, unit_price_inr::text, rewarded_at, kind='REWARD'
		FROM reward_events WHERE user_id=$1 ORDER BY rewarded_at, id`, userID)
	if err != nil {
		return nil, err
	}
	var events []event
	symbolSet := map[string]bool{}
	for rows.Next() {
		var e event
		var qty string
		var paid *string
		if err := rows.Scan(&e.symbol, &qty, &paid, &e.at, &e.isReward); err != nil {
			rows.Close()
			return nil, err
		}
		e.qty, e.paid = dec(qty), decPtr(paid)
		events = append(events, e)
		symbolSet[e.symbol] = true
	}
	rows.Close()
	if len(events) == 0 {
		return out, nil
	}
	symbols := make([]string, 0, len(symbolSet))
	for sym := range symbolSet {
		symbols = append(symbols, sym)
	}

	// step 2: the last price of each day, for each symbol (one query for all days)
	closes := map[string]map[string]decimal.Decimal{} // symbol -> day -> closing price
	priceRows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (symbol, day) symbol, day, price FROM (
			SELECT symbol, to_char(fetched_at AT TIME ZONE $2, 'YYYY-MM-DD') AS day, price_inr::text AS price, fetched_at
			FROM stock_prices WHERE symbol = ANY($1)) x
		ORDER BY symbol, day, fetched_at DESC`, symbols, s.loc.String())
	if err != nil {
		return nil, err
	}
	for priceRows.Next() {
		var symbol, day, price string
		if err := priceRows.Scan(&symbol, &day, &price); err != nil {
			priceRows.Close()
			return nil, err
		}
		if closes[symbol] == nil {
			closes[symbol] = map[string]decimal.Decimal{}
		}
		closes[symbol][day] = dec(price)
	}
	priceRows.Close()

	// step 3: stocks that got delisted. After that date they're worth their frozen final price.
	type delisting struct {
		at    time.Time
		price decimal.Decimal
	}
	delisted := map[string]delisting{}
	delRows, err := s.pool.Query(ctx, `SELECT symbol, effective_at, final_price::text FROM corporate_actions
		WHERE type='DELISTING' AND symbol = ANY($1)`, symbols)
	if err != nil {
		return nil, err
	}
	for delRows.Next() {
		var symbol, price string
		var at time.Time
		if err := delRows.Scan(&symbol, &at, &price); err != nil {
			delRows.Close()
			return nil, err
		}
		delisted[symbol] = delisting{at, dec(price)}
	}
	delRows.Close()

	// step 4: walk the days, keeping a running tally of what the user held
	todayStart := s.dayStart(time.Now())
	held := map[string]decimal.Decimal{}      // shares held per symbol, so far
	lastPrice := map[string]decimal.Decimal{} // most recent price we know per symbol
	hasMarketPrice := map[string]bool{}       // once a real market price exists, it beats "price we paid"
	next := 0
	for day := s.dayStart(events[0].at); day.Before(todayStart); day = day.AddDate(0, 0, 1) {
		dayEnd := day.AddDate(0, 0, 1)
		key := day.Format("2006-01-02")
		rewardedToday := map[string]decimal.Decimal{}

		for ; next < len(events) && events[next].at.Before(dayEnd); next++ {
			e := events[next]
			held[e.symbol] = held[e.symbol].Add(e.qty)
			if e.isReward {
				rewardedToday[e.symbol] = rewardedToday[e.symbol].Add(e.qty)
			}
			if e.paid != nil && !hasMarketPrice[e.symbol] {
				lastPrice[e.symbol] = *e.paid
			}
		}
		for symbol := range symbolSet {
			if p, ok := closes[symbol][key]; ok {
				lastPrice[symbol], hasMarketPrice[symbol] = p, true
			}
		}
		priceOf := func(symbol string) decimal.Decimal {
			if d, ok := delisted[symbol]; ok && !dayEnd.Before(d.at) {
				return d.price
			}
			return lastPrice[symbol]
		}

		entry := models.HistoricalDay{Date: key, Rewards: []models.DayReward{}, RewardsINRValue: decimal.Zero, PortfolioINRValue: decimal.Zero}
		rewardSymbols := make([]string, 0, len(rewardedToday))
		for symbol := range rewardedToday {
			rewardSymbols = append(rewardSymbols, symbol)
		}
		sort.Strings(rewardSymbols)
		for _, symbol := range rewardSymbols {
			value := ledger.Round4(rewardedToday[symbol].Mul(priceOf(symbol)))
			entry.Rewards = append(entry.Rewards, models.DayReward{Symbol: symbol, Quantity: rewardedToday[symbol], INRValue: value})
			entry.RewardsINRValue = entry.RewardsINRValue.Add(value)
		}
		for symbol, qty := range held {
			if !qty.IsZero() {
				entry.PortfolioINRValue = entry.PortfolioINRValue.Add(ledger.Round4(qty.Mul(priceOf(symbol))))
			}
		}
		out.Days = append(out.Days, entry)
	}
	return out, nil
}

// ---------- internal views of the books----------

type LedgerLine struct {
	Account   string  `json:"account"`
	Direction string  `json:"direction"`
	Unit      string  `json:"unit"`
	Symbol    string  `json:"symbol,omitempty"`
	StockQty  *string `json:"stock_qty,omitempty"`
	INRAmount *string `json:"inr_amount,omitempty"`
}

type LedgerTxn struct {
	Description string       `json:"description"`
	CreatedAt   time.Time    `json:"created_at"`
	Lines       []LedgerLine `json:"lines"`
}

// LedgerForEvent shows the debit/credit lines booked for one reward (including all the fees).
func (s *Service) LedgerForEvent(ctx context.Context, eventID string) ([]LedgerTxn, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.description, t.created_at, a.code, l.direction, l.unit, COALESCE(l.symbol,''),
		       l.stock_qty::text, l.inr_amount::text
		FROM reward_events e
		JOIN ledger_transactions t ON t.reward_event_id = e.id
		JOIN ledger_lines l ON l.txn_id = t.id
		JOIN ledger_accounts a ON a.id = l.account_id
		WHERE e.event_id=$1 ORDER BY t.id, l.id`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var txns []LedgerTxn
	var current int64 = -1
	for rows.Next() {
		var txnID int64
		var t LedgerTxn
		var l LedgerLine
		if err := rows.Scan(&txnID, &t.Description, &t.CreatedAt, &l.Account, &l.Direction, &l.Unit, &l.Symbol, &l.StockQty, &l.INRAmount); err != nil {
			return nil, err
		}
		if txnID != current { // a new transaction starts here
			txns = append(txns, LedgerTxn{Description: t.Description, CreatedAt: t.CreatedAt})
			current = txnID
		}
		txns[len(txns)-1].Lines = append(txns[len(txns)-1].Lines, l)
	}
	if len(txns) == 0 {
		return nil, newErr(http.StatusNotFound, "EVENT_NOT_FOUND", "no ledger entries for that event_id")
	}
	return txns, rows.Err()
}

type AccountTotal struct {
	Account string `json:"account"`
	Unit    string `json:"unit"`
	Symbol  string `json:"symbol,omitempty"`
	Debits  string `json:"debits"`
	Credits string `json:"credits"`
}

// LedgerSummary adds up debits and credits per account, e.g. how much we've paid in STT so far.
func (s *Service) LedgerSummary(ctx context.Context) ([]AccountTotal, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.code, l.unit, COALESCE(l.symbol,''),
		  COALESCE(SUM(CASE WHEN l.direction='DEBIT'  THEN COALESCE(l.stock_qty,l.inr_amount) END),0)::text,
		  COALESCE(SUM(CASE WHEN l.direction='CREDIT' THEN COALESCE(l.stock_qty,l.inr_amount) END),0)::text
		FROM ledger_lines l JOIN ledger_accounts a ON a.id=l.account_id
		GROUP BY a.code, l.unit, COALESCE(l.symbol,'') ORDER BY a.code, l.unit, 3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccountTotal{}
	for rows.Next() {
		var t AccountTotal
		if err := rows.Scan(&t.Account, &t.Unit, &t.Symbol, &t.Debits, &t.Credits); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
