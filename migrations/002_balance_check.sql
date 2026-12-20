-- A ledger transaction must balance (debits = credits) for INR and for each stock symbol.
-- Checked at COMMIT, so lines of one transaction can be inserted in any order.
CREATE OR REPLACE FUNCTION check_txn_balanced() RETURNS trigger AS $$
DECLARE
    bad INT;
BEGIN
    SELECT count(*) INTO bad FROM (
        SELECT unit, COALESCE(symbol, '') AS sym,
               SUM(CASE direction WHEN 'DEBIT' THEN COALESCE(stock_qty, inr_amount)
                                  ELSE -COALESCE(stock_qty, inr_amount) END) AS diff
        FROM ledger_lines WHERE txn_id = NEW.txn_id
        GROUP BY unit, COALESCE(symbol, '')
    ) x WHERE diff <> 0;
    IF bad > 0 THEN
        RAISE EXCEPTION 'ledger transaction % is not balanced', NEW.txn_id;
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_ledger_balanced ON ledger_lines;
CREATE CONSTRAINT TRIGGER trg_ledger_balanced
    AFTER INSERT ON ledger_lines
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_txn_balanced();