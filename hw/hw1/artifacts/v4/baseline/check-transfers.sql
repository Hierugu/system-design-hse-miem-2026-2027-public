SELECT
    count(*) AS purchases,
    count(*) FILTER (WHERE p.status = 'completed') AS completed,
    count(DISTINCT p.buyer_id) AS buyers,
    count(DISTINCT old.seat_id) AS seats,
    count(*) FILTER (WHERE old.revoked_at IS NOT NULL AND old.owner_id = p.seller_id) AS revoked,
    count(DISTINCT n.id) FILTER (
        WHERE n.revoked_at IS NULL AND n.owner_id = p.buyer_id
          AND n.previous_ticket_id = old.id AND n.event_id = old.event_id
          AND n.seat_id = old.seat_id AND n.face_value_minor = old.face_value_minor
    ) AS transferred,
    count(*) FILTER (
        WHERE x.succeeded AND x.amount_minor = p.price_minor
          AND pm.status = 'succeeded' AND pm.psp_ref = x.reference
    ) AS matching_charges,
    (SELECT count(*) FROM resale_psp_ledger WHERE succeeded) AS total_resale_charges
FROM resale_purchases p
JOIN resale_listings l ON l.id = p.listing_id
JOIN tickets old ON old.id = l.ticket_id
LEFT JOIN tickets n ON n.id = p.new_ticket_id
LEFT JOIN resale_psp_ledger x ON x.attempt_id = p.id
LEFT JOIN payments pm ON pm.idempotency_key = 'resale:' || p.id::text;
