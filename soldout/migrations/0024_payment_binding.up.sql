ALTER TABLE payments
    ADD COLUMN resale boolean NOT NULL DEFAULT false,
    ADD COLUMN amount_minor bigint CHECK (amount_minor > 0);

UPDATE payments p SET resale = true, amount_minor = x.amount_minor
FROM resale_psp_ledger x
WHERE p.order_id = x.attempt_id AND p.idempotency_key = 'resale:' || x.attempt_id::text;

UPDATE payments p SET amount_minor = (o.amount * 100)::bigint
FROM orders o WHERE p.order_id = o.id AND NOT p.resale;

ALTER TABLE payments ALTER COLUMN amount_minor SET NOT NULL,
    DROP CONSTRAINT payments_idempotency_key_key,
    ADD CONSTRAINT payments_scoped_key UNIQUE (resale, idempotency_key);
