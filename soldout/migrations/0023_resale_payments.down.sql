-- История передач и незаконченные платежи требуют сохранения новой схемы.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM resale_purchases) THEN
        RAISE EXCEPTION 'Есть операции перепродажи, откат небезопасен';
    END IF;
END $$;
DROP TABLE resale_psp_ledger, resale_purchases;
ALTER TABLE resale_listings DROP COLUMN paying, DROP COLUMN reservation_id;
DROP INDEX tickets_owner_current, tickets_event_seat_uidx;
CREATE UNIQUE INDEX tickets_event_seat_uidx ON tickets(event_id,seat_id);
ALTER TABLE tickets DROP COLUMN transfer_no, DROP COLUMN previous_ticket_id, DROP COLUMN revoked_at;
