# Stocky: Assignment Deliverables

Everything the assignment asks for, in one place.

| # | Deliverable | Where |
|---|---|---|
| 1 | Public GitHub repo with the codebase | this repository |
| 2 | API specifications (request/response payloads) | [Section 1](#1-api-specifications) |
| 3 | Database schema with relationships | [Section 2](#2-database-schema) |
| 4 | How edge cases and scaling are handled | [Section 3](#3-edge-cases) and [Section 4](#4-scaling) |

| Instruction | Status |
|---|---|
| Written in Go, using `gin` and `github.com/sirupsen/logrus` | Yes |
| README with a brief explanation of the code | `README.md` |
| PostgreSQL, database named `assignment` | Yes (`DB_NAME=assignment` in `.env`) |
| Postman collection in the repo | `postman/stocky.postman_collection.json` |
| `.env` file shared | `.env` (local-only defaults, no real secrets) |

---

## 1. API specifications

Base URL: `http://localhost:8080`

All money and share quantities are sent as **strings** (exact decimals, never floats).
Every error has the same shape:
```json
{ "error": { "code": "UNKNOWN_SYMBOL", "message": "that symbol isn't a supported stock" } }
```

### 1.1 POST /reward
Record that a user was rewarded some shares of a stock at a given time.

**Request**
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
| Field | Required | Notes |
|---|---|---|
| `event_id` | yes | idempotency key; may instead be sent as an `Idempotency-Key` header |
| `user_id` | yes | created automatically on the first reward |
| `symbol` | yes | e.g. RELIANCE, TCS, INFY, HDFCBANK, ITC |
| `quantity` | yes | 0.000001 to 1,000,000, at most 6 decimals |
| `rewarded_at` | no | defaults to now; cannot be more than 5 minutes in the future |
| `reason` | no | free text |

**Response: 201 Created** (new reward)
```json
{
  "duplicate": false,
  "event": {
    "id": 1,
    "event_id": "evt-001",
    "kind": "REWARD",
    "user_id": "user_1",
    "symbol": "RELIANCE",
    "quantity": "10.500000",
    "unit_price_inr": "2934.2200",
    "price_stale": false,
    "reason": "onboarding",
    "rewarded_at": "2026-12-20T10:00:00+05:30",
    "created_at": "2026-12-20T17:16:41.897668+05:30"
  }
}
```
Fees are never returned here. They exist only in the internal ledger.

| Status | Code | When |
|---|---|---|
| 200 | (`"duplicate": true`) | the exact same request was already processed; the original is returned |
| 400 | `BAD_REQUEST` | body is not valid JSON |
| 409 | `IDEMPOTENCY_CONFLICT` | `event_id` already used with different details |
| 422 | `INVALID_INPUT` | missing event_id, bad quantity, future timestamp |
| 422 | `UNKNOWN_SYMBOL` / `SYMBOL_DELISTED` | symbol not supported / delisted |
| 503 | `PRICE_UNAVAILABLE` | no price has ever been stored and the price service is down |

### 1.2 GET /today-stocks/{userId}
All stock rewards for the user for today (business timezone: Asia/Kolkata).

**Response: 200**
```json
{
  "user_id": "user_1",
  "date": "2026-12-20",
  "rewards": [
    {
      "event_id": "evt-001",
      "symbol": "RELIANCE",
      "quantity": "10.500000",
      "refunded_quantity": "0",
      "net_quantity": "10.500000",
      "reason": "onboarding",
      "rewarded_at": "2026-12-20T10:00:00+05:30"
    }
  ]
}
```
404 `USER_NOT_FOUND` if the user has no rewards recorded.

### 1.3 GET /historical-inr/{userId}
INR value of the user's rewards for all past days, **up to yesterday**. For each day: the value of that day's rewards, and of the whole portfolio, at that day's closing price.

**Response: 200**
```json
{
  "user_id": "user_1",
  "days": [
    {
      "date": "2026-12-19",
      "rewards": [ { "symbol": "TCS", "quantity": "2.000000", "inr_value": "8200.0000" } ],
      "rewards_inr_value": "8200.0000",
      "portfolio_inr_value": "39000.1250"
    }
  ]
}
```
Closing price = the last price stored that day. Days with no price use the previous day's price. Before any price was stored, the price Stocky actually paid is used.

### 1.4 GET /stats/{userId}
Total shares rewarded today (grouped by symbol, net of refunds) and the current INR value of the portfolio.

**Response: 200**
```json
{
  "user_id": "user_1",
  "date": "2026-12-20",
  "shares_rewarded_today": [ { "symbol": "RELIANCE", "quantity": "10.500000" } ],
  "portfolio_inr_value": "30809.3100",
  "prices_stale": false
}
```
If a held stock has no price at all, it is listed under `"unpriced_symbols"` instead of being guessed.

### 1.5 GET /portfolio/{userId}  (bonus)
Holdings per symbol with the current INR value.

**Response: 200**
```json
{
  "user_id": "user_1",
  "holdings": [
    {
      "symbol": "RELIANCE",
      "quantity": "10.500000",
      "price_inr": "2934.2200",
      "inr_value": "30809.3100",
      "price_as_of": "2026-12-20T17:00:00+05:30",
      "price_stale": false,
      "delisted": false
    }
  ],
  "total_inr_value": "30809.3100",
  "prices_stale": false
}
```

### 1.6 POST /reward/{eventId}/reverse  (refund / adjustment)
**Request**
```json
{ "adjustment_id": "adj-001", "quantity": "1.5", "reason": "customer refund" }
```
Leave `quantity` out to refund everything still refundable. `adjustment_id` makes the refund safe to repeat.

**Response: 201** (same shape as POST /reward, with `"kind": "ADJUSTMENT"` and a negative `quantity`), or 200 with `"duplicate": true` on a repeat.
Errors: 404 `REWARD_NOT_FOUND`, 422 `NOTHING_TO_REVERSE`, 422 `INSUFFICIENT_HOLDINGS`, 409 `IDEMPOTENCY_CONFLICT`.

### 1.7 Internal (admin) endpoints
No login on these in this assignment; in production they would sit behind authentication.

| Method and path | Purpose |
|---|---|
| `POST /admin/corporate-actions` | apply a split, merger or delisting |
| `POST /admin/prices/refresh` | fetch all prices right now |
| `GET /admin/ledger/{eventId}` | debit and credit lines for one reward (fees visible here) |
| `GET /admin/ledger-summary` | total debits and credits per account |
| `GET /health` | liveness check |

**POST /admin/corporate-actions** examples:
```json
{ "action_key": "split-tcs-1", "type": "SPLIT", "symbol": "TCS", "ratio_old": "1", "ratio_new": "2" }
```
```json
{ "action_key": "merge-1", "type": "MERGER", "symbol": "ITC", "new_symbol": "INFY", "ratio_old": "10", "ratio_new": "1" }
```
```json
{ "action_key": "delist-hdfc-1", "type": "DELISTING", "symbol": "HDFCBANK", "final_price": "1500.00" }
```
**Response: 201**
```json
{ "action_key": "split-tcs-1", "type": "SPLIT", "symbol": "TCS", "users_affected": 3, "duplicate": false }
```
Sending the same `action_key` again returns 200 with `"duplicate": true` and changes nothing.

---

## 2. Database schema

PostgreSQL, database name `assignment`. The SQL is in `migrations/` and is applied automatically when the server starts.

### 2.1 Relationships
```
users 1 ----< reward_events >---- 1 stocks 1 ----< stock_prices
                  |                         1 ----< corporate_actions
                  | 1
                  v
        ledger_transactions 1 ----< ledger_lines >---- 1 ledger_accounts

reward_events.ref_event_id  ---->  reward_events.id    (a refund points to its original reward)
```

### 2.2 Tables

**users**: `id` (PK), `created_at`

**stocks**: `symbol` (PK), `name`, `exchange`, `status` (ACTIVE or DELISTED), `delisted_price NUMERIC(18,4)`, `created_at`

**stock_prices** (append-only history): `id` (PK), `symbol` (FK to stocks), `price_inr NUMERIC(18,4)` (> 0), `fetched_at`. Index on `(symbol, fetched_at DESC)`.

**reward_events** (immutable event log; a user's holding is the sum of their rows):
| Column | Type | Meaning |
|---|---|---|
| `id` | BIGSERIAL PK | |
| `event_id` | TEXT **UNIQUE** | idempotency key (replay protection) |
| `kind` | TEXT | `REWARD` (+qty), `ADJUSTMENT` (refund, -qty), `CORPORATE_ACTION` (+/-) |
| `user_id` | FK users | who |
| `symbol` | FK stocks | what stock |
| `quantity` | **NUMERIC(18,6)** | how many shares (fractional allowed) |
| `unit_price_inr` | NUMERIC(18,4) | price Stocky paid per share |
| `price_stale` | BOOLEAN | price was older than the stale limit |
| `reason` | TEXT | |
| `ref_event_id` | FK reward_events | a refund points to its reward |
| `request_hash` | TEXT | detects the same event_id reused with a different payload |
| `rewarded_at` | TIMESTAMPTZ | when |
| `created_at` | TIMESTAMPTZ | |

CHECK constraints: REWARD quantity > 0, ADJUSTMENT quantity < 0. Indexes on `(user_id, rewarded_at)`, `(user_id, symbol)`, `(ref_event_id)`.

**ledger_accounts**: `id`, `code` (UNIQUE), `name`, `type` (ASSET, LIABILITY, EXPENSE, EQUITY), `owner_user_id`.
System accounts: `BANK_INR`, `STOCK_PURCHASE_COST`, `FEES_BROKERAGE`, `FEES_STT`, `FEES_EXCHANGE`, `FEES_GST`, `EXCHANGE_CLEARING`, `CORPORATE_ACTION_CLEARING`. Plus one `USER:<id>:HOLDINGS` per user.

**ledger_transactions**: `id`, `reward_event_id` (FK), `description`, `created_at`. One per business event.

**ledger_lines**: `id`, `txn_id` (FK), `account_id` (FK), `direction` (DEBIT or CREDIT), `unit` (STOCK or INR), and either
- a stock leg: `symbol` + `stock_qty NUMERIC(18,6)`, or
- a rupee leg: `inr_amount NUMERIC(18,4)`.

A CHECK constraint forces exactly one of the two.

**corporate_actions**: `id`, `action_key` (UNIQUE), `type` (SPLIT, MERGER, DELISTING), `symbol`, `new_symbol`, `ratio_new`, `ratio_old`, `final_price`, `effective_at`, `users_affected`.

### 2.3 Data types
| Value | Type |
|---|---|
| Share quantities | `NUMERIC(18,6)` |
| INR amounts | `NUMERIC(18,4)` |
| Go side | `shopspring/decimal` (no floating point near money) |

### 2.4 Double-entry ledger example
Reward of 10.5 RELIANCE at 2,934.22 (gross 30,809.31):

| Account | Unit | Debit | Credit |
|---|---|---|---|
| USER:u1:HOLDINGS | RELIANCE | 10.5 | |
| EXCHANGE_CLEARING | RELIANCE | | 10.5 |
| STOCK_PURCHASE_COST | INR | 30,809.3100 | |
| FEES_BROKERAGE | INR | 9.2428 | |
| FEES_STT | INR | 30.8093 | |
| FEES_EXCHANGE | INR | 1.0629 | |
| FEES_GST | INR | 1.8550 | |
| BANK_INR | INR | | 30,852.2800 |

Debits equal credits separately for rupees and for each stock symbol. This is checked in Go and again by a deferred Postgres constraint trigger (`002_balance_check.sql`), so an unbalanced entry cannot be committed.

---

## 3. Edge cases

**Duplicate rewards / replay attacks.** `event_id` is UNIQUE and inserts use `ON CONFLICT DO NOTHING`. The same request sent again returns the original with `"duplicate": true` and changes nothing. The same `event_id` with different details returns 409. This also holds when two identical requests arrive at the same instant, because the database arbitrates.

**Stock splits.** An admin applies a split once (unique `action_key`). Each holder gets a new `CORPORATE_ACTION` event for the extra shares, booked against `CORPORATE_ACTION_CLEARING`. Old rewards are never edited, so history stays auditable. The price feed is rebased so valuation stays correct.

**Mergers.** The old symbol is brought to zero and the new symbol is added at the agreed ratio, per user. The old stock is marked DELISTED so it cannot be rewarded again.

**Delisting.** The stock becomes DELISTED with a frozen `delisted_price`. Holdings are valued at that price from then on (also in historical values), new rewards of it are rejected, and it is skipped by the hourly price refresh.

**Rounding errors in INR valuation.**
- No floats anywhere: `NUMERIC` in the database, `decimal` in Go.
- One rule everywhere: banker's rounding to 4 decimal places (`Round4`).
- Each fee and each holding's value is rounded once, and totals are the sum of the rounded lines, so numbers always add up exactly.
- Quantities are limited to 6 decimals; finer input is rejected rather than silently trimmed. Split results round to 6 decimals.

**Price API downtime or stale data.**
- Each fetch is retried 3 times.
- If it still fails, the last known price is kept and nothing crashes.
- If the stored price is older than `PRICE_STALE_AFTER` (3 hours by default), responses carry `price_stale: true` so clients know it is an estimate.
- If a stock has never had a price and the service is down, rewards return 503 and valuations list the stock under `unpriced_symbols`, rather than inventing a number.
- This can be tested with `MOCK_PRICE_FAIL_RATE=1` in `.env`.

**Adjustments / refunds of previously given rewards.** Nothing is edited or deleted. A refund adds a negative `ADJUSTMENT` event linked to the original reward, plus reversing ledger lines: the shares go back to the company and are sold back at the original price. Fees already paid are sunk costs and are not recovered. Partial refunds work, over-refunds are rejected, refunding shares the user no longer holds is rejected, and a row lock stops two refunds of the same reward from racing. Past days' valuations are not rewritten.

**Bad input.** Zero or negative quantity, more than 6 decimals, a timestamp more than 5 minutes in the future, a missing event_id, or an unknown symbol all return a clear error instead of reaching the database.

---

## 4. Scaling

- **Insert-only writes.** Rewards, refunds and ledger lines are all inserts, so there are few hot rows. The only lock is per reward, taken during a refund.
- **Indexes** cover the hot paths: `(user_id, rewarded_at)`, `(user_id, symbol)`, `(symbol, fetched_at DESC)`, and the UNIQUE index on `event_id` for the idempotency check.
- **Stateless API.** Run as many copies as needed behind a load balancer. All correctness lives in Postgres (unique keys, transactions, the balance trigger), not in application memory.
- **Connection pooling** (pgx pool) keeps database connections bounded.
- **Reads.** `stats` and `portfolio` can move to read replicas, or to a holdings table updated in the same transaction as each event.
- **History.** `historical-inr` is computed on request from events plus one price query. For years of history, precompute a daily snapshot table in a nightly job.
- **Price refresh.** Run it on a single instance (a database advisory lock or a separate worker) so replicas don't all fetch. `stock_prices` can be partitioned by month.
- **Real broker.** Buying shares would go behind a queue (Kafka or SQS), reusing `event_id` as the idempotency key, with ledger entries posted when the fill is confirmed.
- **Observability.** Structured logrus logs include method, path, status and latency for every request.

---

## 5. Assumptions

- Fee percentages in `.env` are illustrative, not exact NSE rates.
- "Today" means the calendar day in `APP_TIMEZONE` (Asia/Kolkata).
- Prices come from a built-in mock provider (random +/-2% moves), as the assignment allows. It sits behind a `Provider` interface, so a real feed can replace it.
- The admin endpoints have no authentication, to keep the assignment simple.
