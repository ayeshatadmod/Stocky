# Stocky: stock rewards backend

Stocky is a hypothetical company that rewards users with **fractional shares of Indian stocks** (RELIANCE, TCS, INFY...) for things like onboarding, referrals and trading milestones. When a user is rewarded, Stocky buys the shares, pays all the brokerage, taxes and fees itself, and records everything in an internal **double-entry ledger**. The user always gets the full number of shares and never sees the fees.

**Stack:** Go, Gin (router), logrus (logging), PostgreSQL (database named `assignment`).

## Run it locally

You need Go 1.22+, PostgreSQL 14+, and git. Everything is free; prices come from a built-in mock.

```bash
# 1. create the database (once)
psql -U postgres -c "CREATE DATABASE assignment;"

# 2. check .env: DB_PASSWORD must match your Postgres password

# 3. run (tables are created automatically on startup)
go mod tidy
go run ./cmd/server

# 4. tests
go test ./...
```

The server listens on `http://localhost:8080`. Prices are fetched at startup and then every hour.
A Postman collection is in `postman/stocky.postman_collection.json`. The `.env` file is included on purpose (local defaults only, no real secrets).

## How the code is organised

| Folder | What it does |
|---|---|
| `cmd/server/main.go` | starts everything: config, database, prices, web server |
| `internal/config` | reads `.env` |
| `internal/db` | connects to Postgres and runs the SQL migrations |
| `internal/pricing` | price provider (a mock), stores prices, retries, stale handling |
| `internal/jobs` | the hourly price refresh |
| `internal/ledger` | fee calculation and double-entry postings |
| `internal/service` | the business rules: rewards, refunds, valuation, splits |
| `internal/handlers` | the HTTP layer (Gin routes, error mapping, request logging) |
| `internal/models` | request and response JSON shapes |
| `migrations/` | the SQL schema |

## API

All money and quantities are sent as **strings** (exact decimals, never floats).
Errors always look like `{"error": {"code": "...", "message": "..."}}`.

### POST /reward
Record that a user was rewarded some shares.

```json
{
  "event_id": "evt-001",
  "user_id": "user_1",
  "symbol": "RELIANCE",
  "quantity": "10.5",
  "rewarded_at": "2026-12-20T10:00:00+05:30",
  "reason": "onboarding"
}
```
- `event_id` is required (it can also be sent as an `Idempotency-Key` header). `rewarded_at` and `reason` are optional.
- **201** for a new reward, response: `{"duplicate": false, "event": { "event_id": "evt-001", "symbol": "RELIANCE", "quantity": "10.500000", "unit_price_inr": "2934.2200", "price_stale": false, ... }}`
- **200** with `"duplicate": true` if the same request is sent again.
- **409** `IDEMPOTENCY_CONFLICT` if the same `event_id` is reused with different details.
- **422** `UNKNOWN_SYMBOL`, `SYMBOL_DELISTED` or `INVALID_INPUT`. **503** `PRICE_UNAVAILABLE`.

### GET /today-stocks/{userId}
All rewards for the user today (business timezone: Asia/Kolkata).
```json
{ "user_id": "user_1", "date": "2026-12-20",
  "rewards": [ { "event_id": "evt-001", "symbol": "RELIANCE", "quantity": "10.500000",
                 "refunded_quantity": "0", "net_quantity": "10.500000", "rewarded_at": "..." } ] }
```

### GET /historical-inr/{userId}
For every day from the user's first event up to **yesterday**: the INR value of that day's rewards and of the whole portfolio at that day's closing price.
```json
{ "user_id": "user_1",
  "days": [ { "date": "2026-12-19",
              "rewards": [ { "symbol": "TCS", "quantity": "2.000000", "inr_value": "8200.0000" } ],
              "rewards_inr_value": "8200.0000", "portfolio_inr_value": "39000.1250" } ] }
```

### GET /stats/{userId}
Shares rewarded today (grouped by symbol, net of refunds) and the current INR value of the portfolio.
```json
{ "user_id": "user_1", "date": "2026-12-20",
  "shares_rewarded_today": [ { "symbol": "RELIANCE", "quantity": "10.500000" } ],
  "portfolio_inr_value": "30809.3100", "prices_stale": false }
```

### GET /portfolio/{userId}  (bonus)
Holdings per symbol with the current INR value.
```json
{ "user_id": "user_1",
  "holdings": [ { "symbol": "RELIANCE", "quantity": "10.500000", "price_inr": "2934.2200",
                  "inr_value": "30809.3100", "price_as_of": "...", "price_stale": false, "delisted": false } ],
  "total_inr_value": "30809.3100", "prices_stale": false }
```

### POST /reward/{eventId}/reverse  (refund)
```json
{ "adjustment_id": "adj-001", "quantity": "1.5", "reason": "customer refund" }
```
Leave `quantity` out to refund everything still refundable. Safe to repeat with the same `adjustment_id`.

### Internal (admin) endpoints
There is no login on these in this assignment; in production they would sit behind authentication.

| Endpoint | Purpose |
|---|---|
| `POST /admin/corporate-actions` | apply a `SPLIT`, `MERGER` or `DELISTING` (body: `action_key`, `type`, `symbol`, `new_symbol`, `ratio_old`, `ratio_new`, `final_price`) |
| `POST /admin/prices/refresh` | refresh all prices right now |
| `GET /admin/ledger/{eventId}` | the debit and credit lines for one reward (**fees are visible only here**) |
| `GET /admin/ledger-summary` | total debits and credits per account |
| `GET /health` | liveness check |

## Database schema

```
users 1---* reward_events *---1 stocks 1---* stock_prices
                  |                    1---* corporate_actions
                  * ledger_transactions 1---* ledger_lines *---1 ledger_accounts
reward_events.ref_event_id --> reward_events.id   (a refund points to its original reward)
```

| Table | Purpose |
|---|---|
| `users` | who gets rewards (created on first reward) |
| `stocks` | supported symbols, with status ACTIVE or DELISTED and a frozen price if delisted |
| `stock_prices` | append-only price history |
| `reward_events` | immutable log: REWARD (+), ADJUSTMENT (refund, -), CORPORATE_ACTION (+/-). A user's holding is the sum of their rows. `event_id` is UNIQUE (the idempotency key) |
| `ledger_accounts` | BANK_INR, STOCK_PURCHASE_COST, FEES_BROKERAGE, FEES_STT, FEES_EXCHANGE, FEES_GST, EXCHANGE_CLEARING, CORPORATE_ACTION_CLEARING, and one holdings account per user |
| `ledger_transactions` | one per business event |
| `ledger_lines` | DEBIT and CREDIT lines, either shares (`stock_qty`) or rupees (`inr_amount`) |
| `corporate_actions` | one row per split, merger or delisting, unique `action_key` |

**Data types:** share quantities are `NUMERIC(18,6)` and INR amounts are `NUMERIC(18,4)`. Go uses `shopspring/decimal`, so no floating point touches money.

**Example ledger entry:** 10.5 RELIANCE at 2,934.22 (gross 30,809.31)

| Account | Debit | Credit |
|---|---|---|
| USER:u1:HOLDINGS (shares) | 10.5 | |
| EXCHANGE_CLEARING (shares) | | 10.5 |
| STOCK_PURCHASE_COST | 30,809.3100 | |
| FEES_BROKERAGE, STT, EXCHANGE, GST | 9.2428 / 30.8093 / 1.0629 / 1.8550 | |
| BANK_INR | | 30,852.2800 |

Debits equal credits separately for rupees and for each stock. This is checked in Go and again by a Postgres trigger.

## Edge cases

| Case | How it is handled |
|---|---|
| **Duplicate rewards / replay** | `event_id` is UNIQUE and inserts use `ON CONFLICT DO NOTHING`. The same request again returns the original with `duplicate: true`. A different payload with the same id returns 409. Safe even when two identical requests arrive at the same instant. |
| **Stock splits** | An admin applies a SPLIT once (unique `action_key`). Each holder gets a new CORPORATE_ACTION event for the extra shares. Old rewards are never edited, and the price feed is rebased. |
| **Mergers** | The old symbol goes to zero and the new symbol is added at the agreed ratio. The old stock is marked delisted. |
| **Delisting** | The stock is marked DELISTED with a frozen final price. Holdings are valued at that price, and new rewards of it are rejected. |
| **Rounding** | One rule everywhere: banker's rounding to 4 decimal places. Each fee and each holding is rounded once, and totals are the sum of the rounded lines, so numbers always add up. Quantities are limited to 6 decimals, and finer input is rejected. |
| **Price API down / stale data** | Each fetch is retried 3 times. If it still fails, the last known price is kept. If a price is older than `PRICE_STALE_AFTER` (3h by default), responses carry `price_stale: true`. If a stock has never had a price and the API is down, rewards return 503, and valuations list it under `unpriced_symbols` instead of inventing a number. Test with `MOCK_PRICE_FAIL_RATE=1`. |
| **Refunds / adjustments** | Nothing is edited or deleted. A refund adds a negative ADJUSTMENT event plus reversing ledger lines (shares go back to the company, sold back at the original price; fees already paid are not recovered). Partial refunds work, over-refunds and refunding shares the user no longer holds are rejected, and a row lock stops two refunds racing. |
| **Bad input** | Zero or negative quantity, more than 6 decimals, a timestamp more than 5 minutes in the future, or an unknown symbol all return a clear 422. |

## Scaling

- Writes are inserts only (events and ledger lines), with few hot rows.
- Indexes cover the hot paths: `(user_id, rewarded_at)`, `(user_id, symbol)`, and `(symbol, fetched_at DESC)`. The idempotency check uses the UNIQUE index.
- The API is stateless, so it can run as many copies behind a load balancer. All correctness lives in Postgres (unique keys, transactions, the balance trigger).
- Read-heavy endpoints (`stats`, `portfolio`) can use read replicas, or a materialised holdings table updated in the same transaction as each event.
- `historical-inr` is computed on request; for years of history, precompute a daily snapshot table in a nightly job.
- The price refresher should run on one instance only (a database advisory lock or a separate worker). `stock_prices` can be partitioned by month.
- A real broker integration would go behind a queue (Kafka or SQS), reusing `event_id` as the idempotency key, with ledger entries posted when the fill is confirmed.

## Assumptions

- Fee percentages in `.env` are illustrative, not exact NSE rates.
- "Today" uses the `APP_TIMEZONE` setting (Asia/Kolkata).
- The admin endpoints have no authentication, to keep the assignment simple.