-- Stocky schema. Quantities: NUMERIC(18,6). INR: NUMERIC(18,4).

CREATE TABLE IF NOT EXISTS users (
    id         TEXT PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Here status drives edge cases (delisting).
CREATE TABLE IF NOT EXISTS stocks (
    symbol          TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    exchange        TEXT NOT NULL DEFAULT 'NSE',
    status          TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE','DELISTED')),
    delisted_price  NUMERIC(18,4),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Append-only price history (one row per fetch). Latest row = current price.
CREATE TABLE IF NOT EXISTS stock_prices (
    id         BIGSERIAL PRIMARY KEY,
    symbol     TEXT NOT NULL REFERENCES stocks(symbol),
    price_inr  NUMERIC(18,4) NOT NULL CHECK (price_inr > 0),
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_prices_symbol_time ON stock_prices (symbol, fetched_at DESC);

-- Every change in a user's holdings is one immutable row here.
--   REWARD            quantity > 0
--   ADJUSTMENT        quantity < 0   (refund; ref_event_id -> original reward)
--   CORPORATE_ACTION  +/-            (split / merger bookkeeping)
-- event_id is the client-supplied idempotency key (replay protection).
CREATE TABLE IF NOT EXISTS reward_events (
    id               BIGSERIAL PRIMARY KEY,
    event_id         TEXT NOT NULL UNIQUE,
    kind             TEXT NOT NULL CHECK (kind IN ('REWARD','ADJUSTMENT','CORPORATE_ACTION')),
    user_id          TEXT NOT NULL REFERENCES users(id),
    symbol           TEXT NOT NULL REFERENCES stocks(symbol),
    quantity         NUMERIC(18,6) NOT NULL CHECK (quantity <> 0),
    unit_price_inr   NUMERIC(18,4),
    price_stale      BOOLEAN NOT NULL DEFAULT FALSE,
    reason           TEXT,
    ref_event_id     BIGINT REFERENCES reward_events(id),
    request_hash     TEXT NOT NULL,
    rewarded_at      TIMESTAMPTZ NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((kind = 'REWARD' AND quantity > 0) OR (kind = 'ADJUSTMENT' AND quantity < 0) OR kind = 'CORPORATE_ACTION')
);
CREATE INDEX IF NOT EXISTS idx_reward_user_time ON reward_events (user_id, rewarded_at);
CREATE INDEX IF NOT EXISTS idx_reward_user_symbol ON reward_events (user_id, symbol);
CREATE INDEX IF NOT EXISTS idx_reward_ref ON reward_events (ref_event_id);

----------------- Double-entry ledger ----------------
CREATE TABLE IF NOT EXISTS ledger_accounts (
    id            BIGSERIAL PRIMARY KEY,
    code          TEXT NOT NULL UNIQUE,
    name          TEXT NOT NULL,
    type          TEXT NOT NULL CHECK (type IN ('ASSET','LIABILITY','EXPENSE','EQUITY')),
    owner_user_id TEXT REFERENCES users(id)
);

CREATE TABLE IF NOT EXISTS ledger_transactions (
    id              BIGSERIAL PRIMARY KEY,
    reward_event_id BIGINT NOT NULL REFERENCES reward_events(id),
    description     TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_ledger_txn_event ON ledger_transactions (reward_event_id);

-- A line is either a STOCK leg (symbol + stock_qty) or an INR leg (inr_amount).
CREATE TABLE IF NOT EXISTS ledger_lines (
    id         BIGSERIAL PRIMARY KEY,
    txn_id     BIGINT NOT NULL REFERENCES ledger_transactions(id),
    account_id BIGINT NOT NULL REFERENCES ledger_accounts(id),
    direction  TEXT NOT NULL CHECK (direction IN ('DEBIT','CREDIT')),
    unit       TEXT NOT NULL CHECK (unit IN ('STOCK','INR')),
    symbol     TEXT REFERENCES stocks(symbol),
    stock_qty  NUMERIC(18,6),
    inr_amount NUMERIC(18,4),
    CHECK (
        (unit = 'STOCK' AND symbol IS NOT NULL AND stock_qty > 0 AND inr_amount IS NULL) OR
        (unit = 'INR'   AND symbol IS NULL     AND inr_amount > 0 AND stock_qty IS NULL)
    )
);
CREATE INDEX IF NOT EXISTS idx_lines_txn ON ledger_lines (txn_id);
CREATE INDEX IF NOT EXISTS idx_lines_account ON ledger_lines (account_id);

-- Stock splits / mergers / delistings, applied exactly once (unique key).
CREATE TABLE IF NOT EXISTS corporate_actions (
    id             BIGSERIAL PRIMARY KEY,
    action_key     TEXT NOT NULL UNIQUE,
    type           TEXT NOT NULL CHECK (type IN ('SPLIT','MERGER','DELISTING')),
    symbol         TEXT NOT NULL REFERENCES stocks(symbol),
    new_symbol     TEXT REFERENCES stocks(symbol),
    ratio_new      NUMERIC(18,6),
    ratio_old      NUMERIC(18,6),
    final_price    NUMERIC(18,4),
    effective_at   TIMESTAMPTZ NOT NULL,
    users_affected INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Seed instruments and system ledger accounts.
INSERT INTO stocks (symbol, name) VALUES
    ('RELIANCE','Reliance Industries'),
    ('TCS','Tata Consultancy Services'),
    ('INFY','Infosys'),
    ('HDFCBANK','HDFC Bank'),
    ('ITC','ITC Limited')
ON CONFLICT DO NOTHING;

INSERT INTO ledger_accounts (code, name, type) VALUES
    ('EXCHANGE_CLEARING',          'Shares bought from NSE/BSE (stock units)', 'ASSET'),
    ('CORPORATE_ACTION_CLEARING',  'Corporate action offset (stock units)',    'EQUITY'),
    ('BANK_INR',                   'Company bank account (INR)',               'ASSET'),
    ('STOCK_PURCHASE_COST',        'Cost of shares given as rewards',          'EXPENSE'),
    ('FEES_BROKERAGE',             'Brokerage paid',                           'EXPENSE'),
    ('FEES_STT',                   'Securities Transaction Tax paid',          'EXPENSE'),
    ('FEES_EXCHANGE',              'Exchange / SEBI / stamp charges paid',     'EXPENSE'),
    ('FEES_GST',                   'GST on brokerage paid',                    'EXPENSE')
ON CONFLICT DO NOTHING;