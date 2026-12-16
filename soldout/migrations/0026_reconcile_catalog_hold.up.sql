-- На старой V4 в журнале уже стояла версия 22–25, но колонку каталога она не создавала.
ALTER TABLE catalog_seat_state ADD COLUMN IF NOT EXISTS hold_id uuid;
