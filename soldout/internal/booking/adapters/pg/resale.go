package pg

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

type Resale struct {
	pool     *db.Pool
	tickets  api.ResaleTickets
	ttl      time.Duration
	payments api.PaymentGateway
}

func NewResale(pool *db.Pool, tickets api.ResaleTickets, ttl time.Duration, payments api.PaymentGateway) *Resale {
	return &Resale{pool: pool, tickets: tickets, ttl: ttl, payments: payments}
}

// Все изменения объявления берут ту же блокировку билета, что и сканер.
func (s *Resale) withTicket(ctx context.Context, id uuid.UUID, fn func(pgx.Tx, api.ResaleTicket) error) error {
	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		ticket, err := s.tickets.LockByID(ctx, tx, id)
		if err != nil {
			return err
		}
		return fn(tx, ticket)
	})
}

func (s *Resale) List(ctx context.Context, ticketID, listingID, seller uuid.UUID, price int64) error {
	return s.withTicket(ctx, ticketID, func(tx pgx.Tx, t api.ResaleTicket) error {
		if err := domain.CheckListing(t, seller, price); err != nil {
			return err
		}
		// Идентификатор объявления задаёт клиент: повтор не создаёт второе объявление.
		tag, err := tx.Exec(ctx, `/* booking.list_ticket */ INSERT INTO resale_listings(id,ticket_id,price_minor)
   VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, listingID, t.ID, price)
		if err != nil || tag.RowsAffected() == 1 {
			return err
		}
		var same bool
		err = tx.QueryRow(ctx, `/* booking.same_listing */ SELECT EXISTS(
   SELECT 1 FROM resale_listings WHERE id=$1 AND ticket_id=$2 AND price_minor=$3 AND NOT closed)`, listingID, t.ID, price).Scan(&same)
		if err == nil && !same {
			return api.ErrResaleConflict
		}
		return err
	})
}

func (s *Resale) Withdraw(ctx context.Context, ticketID, listingID, seller uuid.UUID) error {
	return s.withTicket(ctx, ticketID, func(tx pgx.Tx, t api.ResaleTicket) error {
		if t.OwnerID != seller {
			return api.ErrResaleOwner
		}
		tag, err := tx.Exec(ctx, `/* booking.withdraw_listing */ UPDATE resale_listings
   SET closed=true, buyer_id=NULL, reservation_id=NULL, reserved_until=NULL WHERE id=$1 AND ticket_id=$2
   AND NOT paying AND (reserved_until IS NULL OR reserved_until <= clock_timestamp())`, listingID, t.ID)
		if err == nil && tag.RowsAffected() == 0 {
			return api.ErrResaleConflict
		}
		return err
	})
}

func (s *Resale) Reserve(ctx context.Context, ticketID, listingID, buyer uuid.UUID) (api.Reservation, error) {
	var res api.Reservation
	err := s.withTicket(ctx, ticketID, func(tx pgx.Tx, t api.ResaleTicket) error {
		if t.Used || t.Revoked {
			return api.ErrResaleConflict
		}
		if buyer == t.OwnerID {
			return api.ErrResaleOwner
		}
		err := tx.QueryRow(ctx, `/* booking.reserve_listing */ WITH at AS (SELECT clock_timestamp() AS ts)
   UPDATE resale_listings SET buyer_id=$3, reservation_id=CASE WHEN reserved_until > at.ts THEN reservation_id ELSE gen_random_uuid() END, reserved_until=CASE WHEN reserved_until > at.ts THEN reserved_until
    ELSE at.ts + $4::bigint * interval '1 microsecond' END FROM at
   WHERE id=$1 AND ticket_id=$2 AND NOT closed
    AND NOT paying AND (buyer_id IS NULL OR buyer_id=$3 OR reserved_until<=at.ts)
   RETURNING reservation_id, reserved_until`, listingID, t.ID, buyer, s.ttl.Microseconds()).Scan(&res.ID, &res.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return api.ErrResaleConflict
		}
		return err
	})
	return res, err
}

func (s *Resale) CancelReservation(ctx context.Context, ticketID, listingID, buyer, reservationID uuid.UUID) error {
	return s.withTicket(ctx, ticketID, func(tx pgx.Tx, t api.ResaleTicket) error {
		tag, err := tx.Exec(ctx, `/* booking.cancel_reservation */ UPDATE resale_listings SET buyer_id=NULL,reservation_id=NULL,reserved_until=NULL
   WHERE id=$1 AND ticket_id=$2 AND buyer_id=$3 AND reservation_id=$4 AND NOT paying AND NOT closed`, listingID, t.ID, buyer, reservationID)
		if err == nil && tag.RowsAffected() == 0 {
			return api.ErrResaleConflict
		}
		return err
	})
}

func (s *Resale) Admit(ctx context.Context, code string) error {
	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := s.tickets.LockByCode(ctx, tx, code)
		if err != nil {
			return err
		}
		if t.Used || t.Revoked {
			return api.ErrResaleConflict
		}
		var reserved bool
		err = tx.QueryRow(ctx, `/* booking.check_reserved */ SELECT EXISTS(
   SELECT 1 FROM resale_listings WHERE ticket_id=$1 AND NOT closed AND (paying OR reserved_until>clock_timestamp()))`, t.ID).Scan(&reserved)
		if err != nil {
			return err
		}
		if reserved {
			return api.ErrResaleConflict
		}
		_, err = tx.Exec(ctx, `/* booking.close_on_entry */ UPDATE resale_listings SET closed=true,buyer_id=NULL,reservation_id=NULL,reserved_until=NULL
   WHERE ticket_id=$1 AND NOT closed`, t.ID)
		if err != nil {
			return err
		}
		return s.tickets.MarkUsed(ctx, tx, t.ID)
	})
}
