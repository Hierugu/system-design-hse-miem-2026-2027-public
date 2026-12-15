DROP TABLE resale_listings;
ALTER TABLE tickets DROP COLUMN used_at, DROP COLUMN transfer_limit,
                    DROP COLUMN face_value_minor, DROP COLUMN owner_id;
