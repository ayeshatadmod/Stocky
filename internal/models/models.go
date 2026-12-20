// Package models holds the JSON shapes that go in and out of the API.
package models

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---------- what clients send us ----------

// RewardRequest is the body of POST /reward.
type RewardRequest struct {
	EventID    string          `json:"event_id"` // the idempotency key: same id twice means same reward, never two
	UserID     string          `json:"user_id" binding:"required"`
	Symbol     string          `json:"symbol" binding:"required"`
	Quantity   decimal.Decimal `json:"quantity" binding:"required"`
	RewardedAt *time.Time      `json:"rewarded_at"` // optional, we use "now" if it's missing
	Reason     string          `json:"reason"`
}

// ReverseRequest is the body of a refund. Leave quantity out to refund everything that's left.
type ReverseRequest struct {
	AdjustmentID string           `json:"adjustment_id"` // idempotency key for the refund itself
	Quantity     *decimal.Decimal `json:"quantity"`
	Reason       string           `json:"reason"`
}

// CorporateActionRequest describes a split, merger or delisting (an admin does this).
type CorporateActionRequest struct {
	ActionKey   string           `json:"action_key" binding:"required"` // applied once only, even if sent twice
	Type        string           `json:"type" binding:"required"`       // SPLIT, MERGER or DELISTING
	Symbol      string           `json:"symbol" binding:"required"`
	NewSymbol   string           `json:"new_symbol"` // only for MERGER
	RatioNew    *decimal.Decimal `json:"ratio_new"`  // a 1:2 split is ratio_old=1, ratio_new=2
	RatioOld    *decimal.Decimal `json:"ratio_old"`
	FinalPrice  *decimal.Decimal `json:"final_price"` // only for DELISTING
	EffectiveAt *time.Time       `json:"effective_at"`
}

// ---------- what we send back ----------

// RewardEvent is one row of the event log. Notice there are no fees here:
// fees are the company's business and only show up in the internal ledger.
type RewardEvent struct {
	ID           int64            `json:"id"`
	EventID      string           `json:"event_id"`
	Kind         string           `json:"kind"`
	UserID       string           `json:"user_id"`
	Symbol       string           `json:"symbol"`
	Quantity     decimal.Decimal  `json:"quantity"`
	UnitPriceINR *decimal.Decimal `json:"unit_price_inr,omitempty"`
	PriceStale   bool             `json:"price_stale"`
	Reason       string           `json:"reason,omitempty"`
	RefEventID   *int64           `json:"ref_event_internal_id,omitempty"`
	RewardedAt   time.Time        `json:"rewarded_at"`
	CreatedAt    time.Time        `json:"created_at"`
}

// RewardResponse wraps the event and says whether this was a replay of an earlier request.
type RewardResponse struct {
	Duplicate bool        `json:"duplicate"`
	Event     RewardEvent `json:"event"`
}

type TodayReward struct {
	EventID          string          `json:"event_id"`
	Symbol           string          `json:"symbol"`
	Quantity         decimal.Decimal `json:"quantity"`
	RefundedQuantity decimal.Decimal `json:"refunded_quantity"`
	NetQuantity      decimal.Decimal `json:"net_quantity"`
	Reason           string          `json:"reason,omitempty"`
	RewardedAt       time.Time       `json:"rewarded_at"`
}

type TodayResponse struct {
	UserID  string        `json:"user_id"`
	Date    string        `json:"date"`
	Rewards []TodayReward `json:"rewards"`
}

type SymbolQty struct {
	Symbol   string          `json:"symbol"`
	Quantity decimal.Decimal `json:"quantity"`
}

type StatsResponse struct {
	UserID              string          `json:"user_id"`
	Date                string          `json:"date"`
	SharesRewardedToday []SymbolQty     `json:"shares_rewarded_today"`
	PortfolioINRValue   decimal.Decimal `json:"portfolio_inr_value"`
	PricesStale         bool            `json:"prices_stale"`
	UnpricedSymbols     []string        `json:"unpriced_symbols,omitempty"`
}

// Holding is one stock in a user's portfolio. Price fields are nil when we have no price at all.
type Holding struct {
	Symbol     string           `json:"symbol"`
	Quantity   decimal.Decimal  `json:"quantity"`
	PriceINR   *decimal.Decimal `json:"price_inr"`
	INRValue   *decimal.Decimal `json:"inr_value"`
	PriceAsOf  *time.Time       `json:"price_as_of,omitempty"`
	PriceStale bool             `json:"price_stale"`
	Delisted   bool             `json:"delisted"`
}

type PortfolioResponse struct {
	UserID          string          `json:"user_id"`
	Holdings        []Holding       `json:"holdings"`
	TotalINRValue   decimal.Decimal `json:"total_inr_value"`
	PricesStale     bool            `json:"prices_stale"`
	UnpricedSymbols []string        `json:"unpriced_symbols,omitempty"`
}

type DayReward struct {
	Symbol   string          `json:"symbol"`
	Quantity decimal.Decimal `json:"quantity"`
	INRValue decimal.Decimal `json:"inr_value"`
}

type HistoricalDay struct {
	Date              string          `json:"date"`
	Rewards           []DayReward     `json:"rewards"`
	RewardsINRValue   decimal.Decimal `json:"rewards_inr_value"`
	PortfolioINRValue decimal.Decimal `json:"portfolio_inr_value"`
}

type HistoricalResponse struct {
	UserID string          `json:"user_id"`
	Days   []HistoricalDay `json:"days"`
}
