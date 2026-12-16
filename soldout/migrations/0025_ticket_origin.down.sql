DROP INDEX tickets_order_seat_uniq;
UPDATE tickets SET order_id = resale_purchase_id WHERE resale_purchase_id IS NOT NULL;
ALTER TABLE tickets DROP COLUMN resale_purchase_id;
CREATE UNIQUE INDEX tickets_order_seat_uniq ON tickets(order_id, seat_id);
