-- Если ключи пересекаются, PostgreSQL отклоняет весь откат.
ALTER TABLE payments ADD CONSTRAINT payments_idempotency_key_key UNIQUE (idempotency_key),
    DROP CONSTRAINT payments_scoped_key, DROP COLUMN amount_minor, DROP COLUMN resale;
