ALTER TABLE tickets
    ADD COLUMN owner_id uuid,
    ADD COLUMN face_value_minor bigint CHECK (face_value_minor > 0),
    ADD COLUMN transfer_limit bigint NOT NULL DEFAULT COALESCE(NULLIF(current_setting('soldout.resale_limit', true), '')::bigint, 3) CHECK (transfer_limit >= 0),
    ADD COLUMN used_at timestamptz;

-- В первичном заказе lesson-5 у всех мест была одна цена.
UPDATE tickets t
SET owner_id = o.user_id, face_value_minor = (o.amount * 100 / items.n)::bigint
FROM orders o
JOIN (SELECT order_id, count(*) AS n FROM order_items GROUP BY order_id) items ON items.order_id = o.id
WHERE t.order_id = o.id;

ALTER TABLE tickets ALTER COLUMN owner_id SET NOT NULL,
                    ALTER COLUMN face_value_minor SET NOT NULL,
                    ALTER COLUMN transfer_limit DROP DEFAULT;

CREATE TABLE resale_listings (
    id uuid PRIMARY KEY,
    ticket_id uuid NOT NULL,
    price_minor bigint NOT NULL CHECK (price_minor > 0),
    closed boolean NOT NULL DEFAULT false,
    buyer_id uuid,
    reserved_until timestamptz,
    CHECK ((buyer_id IS NULL) = (reserved_until IS NULL)),
    CHECK (NOT closed OR buyer_id IS NULL)
);
COMMENT ON TABLE resale_listings IS 'booking: предложения о перепродаже и резерв покупателя';
CREATE UNIQUE INDEX resale_open_ticket ON resale_listings (ticket_id) WHERE NOT closed;
