-- Старая ветка V4 использовала 0022 для объявлений. В main этот номер занят каталогом.
-- Завершённую миграцию V4 узнаём по таблице, созданной вместе с полями билета.
DO $bootstrap$
BEGIN
    IF to_regclass('resale_listings') IS NULL THEN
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
    END IF;
END
$bootstrap$;

ALTER TABLE tickets
    ADD COLUMN revoked_at timestamptz,
    ADD COLUMN previous_ticket_id uuid UNIQUE REFERENCES tickets(id),
    ADD COLUMN transfer_no bigint NOT NULL DEFAULT 0 CHECK (transfer_no BETWEEN 0 AND transfer_limit);
DROP INDEX tickets_event_seat_uidx;
CREATE UNIQUE INDEX tickets_event_seat_uidx ON tickets(event_id, seat_id) WHERE revoked_at IS NULL;
CREATE INDEX tickets_owner_current ON tickets(owner_id) WHERE revoked_at IS NULL;

ALTER TABLE resale_listings ADD COLUMN reservation_id uuid, ADD COLUMN paying boolean NOT NULL DEFAULT false;
UPDATE resale_listings SET reservation_id=gen_random_uuid() WHERE buyer_id IS NOT NULL;
ALTER TABLE resale_listings ADD CHECK ((buyer_id IS NULL) = (reservation_id IS NULL)),
    ADD CHECK (NOT paying OR (NOT closed AND buyer_id IS NOT NULL));

CREATE TABLE resale_purchases (
    id uuid PRIMARY KEY,
    listing_id uuid NOT NULL REFERENCES resale_listings(id),
    event_id uuid NOT NULL,
    seller_id uuid NOT NULL,
    buyer_id uuid NOT NULL,
    price_minor bigint NOT NULL CHECK (price_minor > 0),
    status text NOT NULL CHECK (status IN ('pending','completed','declined')),
    new_ticket_id uuid UNIQUE,
    retry_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'completed') = (new_ticket_id IS NOT NULL))
);
COMMENT ON TABLE resale_purchases IS 'booking: оплата и результат передачи по ID резерва';
CREATE UNIQUE INDEX resale_one_purchase ON resale_purchases(listing_id) WHERE status IN ('pending','completed');
CREATE INDEX resale_recovery_due ON resale_purchases(retry_at) WHERE status='pending';
CREATE INDEX resale_buyer_event ON resale_purchases(buyer_id,event_id) WHERE status IN ('pending','completed');
CREATE INDEX resale_seller_event ON resale_purchases(seller_id,event_id) WHERE status='completed';

CREATE TABLE resale_psp_ledger (
    attempt_id uuid PRIMARY KEY,
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    succeeded boolean NOT NULL,
    reference text NOT NULL,
    reason text NOT NULL
);
COMMENT ON TABLE resale_psp_ledger IS 'payment: журнал операций учебного платёжного провайдера';
