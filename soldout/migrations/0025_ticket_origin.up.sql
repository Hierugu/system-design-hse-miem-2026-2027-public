ALTER TABLE tickets ADD COLUMN resale_purchase_id uuid UNIQUE;
DROP INDEX tickets_order_seat_uniq;

-- В прежней схеме у замены order_id содержал ID покупки перепродажи.
WITH RECURSIVE chain AS (
    SELECT id, order_id AS initial_order FROM tickets WHERE previous_ticket_id IS NULL
    UNION ALL
    SELECT t.id, c.initial_order FROM tickets t JOIN chain c ON t.previous_ticket_id = c.id
)
UPDATE tickets t SET resale_purchase_id = t.order_id, order_id = c.initial_order
FROM chain c WHERE t.id = c.id AND t.previous_ticket_id IS NOT NULL;

ALTER TABLE tickets ADD CONSTRAINT ticket_origin_kind
    CHECK ((previous_ticket_id IS NULL) = (resale_purchase_id IS NULL));
CREATE UNIQUE INDEX tickets_order_seat_uniq ON tickets(order_id, seat_id) WHERE previous_ticket_id IS NULL;
