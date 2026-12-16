package pg

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
	"github.com/nikolaysavelev/soldout/internal/ticketing/domain"
)

const lockFields = "SELECT id, owner_id, face_value_minor, transfer_limit, used_at IS NOT NULL, event_id, revoked_at IS NOT NULL, transfer_no FROM tickets"

func (r *Repo) LockByID(ctx context.Context, tx db.DBTX, id uuid.UUID) (api.ResaleTicket, error) {
	return scanLocked(tx.QueryRow(ctx, "/* ticketing.lock_id */ "+lockFields+" WHERE id=$1 FOR UPDATE", id))
}

func (r *Repo) LockByCode(ctx context.Context, tx db.DBTX, code string) (api.ResaleTicket, error) {
	return scanLocked(tx.QueryRow(ctx, "/* ticketing.lock_code */ "+lockFields+" WHERE code=$1 FOR UPDATE", code))
}

func scanLocked(row pgx.Row) (api.ResaleTicket, error) {
	var t api.ResaleTicket
	err := row.Scan(&t.ID, &t.OwnerID, &t.FaceValueMinor, &t.TransferLimit, &t.Used, &t.EventID, &t.Revoked, &t.TransferNo)
	if errors.Is(err, pgx.ErrNoRows) {
		err = api.ErrResaleNotFound
	}
	return t, err
}

func (r *Repo) MarkUsed(ctx context.Context, tx db.DBTX, id uuid.UUID) error {
	_, err := tx.Exec(ctx, "/* ticketing.mark_used */ UPDATE tickets SET used_at=clock_timestamp() WHERE id=$1", id)
	return err
}

func (r *Repo) Transfer(ctx context.Context, tx db.DBTX, t api.ResaleTicket, buyer, purchase uuid.UUID) (uuid.UUID, error) {
	var issued uuid.UUID
	err := tx.QueryRow(ctx, `/* ticketing.transfer */
		WITH revoked AS (
			UPDATE tickets SET revoked_at = clock_timestamp()
			WHERE id = $1 AND revoked_at IS NULL AND used_at IS NULL AND transfer_no < transfer_limit
			RETURNING id, order_id, event_id, seat_id, face_value_minor, transfer_limit, transfer_no
		)
		INSERT INTO tickets (id, order_id, event_id, seat_id, code, issued_at, owner_id,
		                     face_value_minor, transfer_limit, transfer_no, previous_ticket_id, resale_purchase_id)
		SELECT $2, order_id, event_id, seat_id, $4, $5, $6, face_value_minor, transfer_limit, transfer_no + 1, id, $3
		FROM revoked
		RETURNING id`, t.ID, uuid.New(), purchase, domain.NewCode(), time.Now(), buyer).Scan(&issued)
	return issued, err
}
