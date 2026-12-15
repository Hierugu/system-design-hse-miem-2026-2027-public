// Package pg — таблица tickets.
package pg

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nikolaysavelev/soldout/internal/platform/db"
	"github.com/nikolaysavelev/soldout/internal/ticketing/domain"
)

// Repo — реализация app.Repository.
type Repo struct{ db db.DBTX }

// New создаёт репозиторий.
func New(d db.DBTX) *Repo { return &Repo{db: d} }

// InsertIfAbsent — ON CONFLICT (order_id, seat_id) DO NOTHING.
func (r *Repo) InsertIfAbsent(ctx context.Context, t domain.Ticket) (bool, error) {
	tag, err := r.db.Exec(ctx, `/* ticketing.insert */
		INSERT INTO tickets (id, order_id, event_id, seat_id, code, issued_at, owner_id, face_value_minor, transfer_limit) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (order_id, seat_id) WHERE previous_ticket_id IS NULL DO NOTHING`, t.ID, t.OrderID, t.EventID, t.SeatID, t.Code, t.IssuedAt, t.OwnerID, t.FaceValueMinor, t.TransferLimit)
	if err != nil {
		return false, fmt.Errorf("ticketing/pg: insert: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ListByOrders — билеты по списку заказов.
func (r *Repo) ListByOrders(ctx context.Context, orderIDs []uuid.UUID) ([]domain.Ticket, error) {
	rows, err := r.db.Query(ctx, `/* ticketing.list_by_orders */
		SELECT id, order_id, event_id, seat_id, code, issued_at, resale_purchase_id FROM tickets WHERE (order_id = ANY($1) AND previous_ticket_id IS NULL OR resale_purchase_id = ANY($1)) AND revoked_at IS NULL ORDER BY issued_at, seat_id`, orderIDs)
	return readTickets(rows, err)
}

func (r *Repo) ListByOwner(ctx context.Context, owner uuid.UUID) ([]domain.Ticket, error) {
	rows, err := r.db.Query(ctx, `/* ticketing.by_owner */ SELECT id,order_id,event_id,seat_id,code,issued_at,resale_purchase_id FROM tickets WHERE owner_id=$1 AND revoked_at IS NULL ORDER BY issued_at,seat_id`, owner)
	return readTickets(rows, err)
}

func readTickets(rows pgx.Rows, err error) ([]domain.Ticket, error) {
	if err != nil {
		return nil, fmt.Errorf("ticketing/pg: list: %w", err)
	}
	defer rows.Close()
	var out []domain.Ticket
	for rows.Next() {
		var t domain.Ticket
		if err := rows.Scan(&t.ID, &t.OrderID, &t.EventID, &t.SeatID, &t.Code, &t.IssuedAt, &t.ResalePurchaseID); err != nil {
			return nil, fmt.Errorf("ticketing/pg: scan: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
