package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

type purchase struct {
	api.ResalePayment
	ticket, listing, buyer uuid.UUID
	price                  int64
}

func loadPurchase(ctx context.Context, q db.DBTX, id uuid.UUID) (purchase, error) {
	var p purchase
	err := q.QueryRow(ctx, `/* booking.read_purchase */ SELECT p.id,p.status,p.new_ticket_id,l.ticket_id,p.listing_id,p.buyer_id,p.price_minor
 FROM resale_purchases p JOIN resale_listings l ON l.id=p.listing_id WHERE p.id=$1`, id).
		Scan(&p.ID, &p.Status, &p.TicketID, &p.ticket, &p.listing, &p.buyer, &p.price)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, api.ErrResaleNotFound
	}
	return p, err
}

func (s *Resale) Purchase(ctx context.Context, id uuid.UUID) (api.ResalePayment, error) {
	p, err := loadPurchase(ctx, s.pool, id)
	return p.ResalePayment, err
}

func (s *Resale) PaymentStatus(ctx context.Context, ticket, listing, id uuid.UUID) (api.ResalePayment, error) {
	p, err := loadPurchase(ctx, s.pool, id)
	if err == nil && (p.ticket != ticket || p.listing != listing) {
		err = api.ErrResaleNotFound
	}
	return p.ResalePayment, err
}

func (s *Resale) Pay(ctx context.Context, ticket, listing, buyer, id uuid.UUID) (api.ResalePayment, error) {
	var p purchase
	err := s.withTicket(ctx, ticket, func(tx pgx.Tx, t api.ResaleTicket) error {
		prior, err := loadPurchase(ctx, tx, id)
		if err == nil {
			if prior.ticket != ticket || prior.listing != listing || prior.buyer != buyer {
				return api.ErrResaleConflict
			}
			p = prior
			return nil
		}
		if !errors.Is(err, api.ErrResaleNotFound) {
			return err
		}
		if t.Used || t.Revoked || t.TransferNo >= t.TransferLimit {
			return api.ErrResaleConflict
		}
		var price int64
		err = tx.QueryRow(ctx, `/* booking.start_resale_pay */ UPDATE resale_listings SET paying=true
   WHERE id=$1 AND ticket_id=$2 AND buyer_id=$3 AND reservation_id=$4 AND NOT closed AND NOT paying AND reserved_until>clock_timestamp() RETURNING price_minor`, listing, ticket, buyer, id).Scan(&price)
		if errors.Is(err, pgx.ErrNoRows) {
			return api.ErrResaleConflict
		}
		if err != nil {
			return err
		}
		n, err := (&queries{db: tx}).CountUserHolds(ctx, t.EventID, buyer)
		if err != nil {
			return err
		}
		if !domain.CanHoldMore(n) {
			return api.ErrHoldLimit
		}
		_, err = tx.Exec(ctx, `/* booking.save_purchase */ INSERT INTO resale_purchases(id,listing_id,event_id,seller_id,buyer_id,price_minor,status,retry_at)
   VALUES($1,$2,$3,$4,$5,$6,'pending',now()+interval '2 seconds')`, id, listing, t.EventID, t.OwnerID, buyer, price)
		p = purchase{ResalePayment: api.ResalePayment{ID: id, Status: "pending"}, ticket: ticket, listing: listing, buyer: buyer, price: price}
		return err
	})
	if err != nil {
		return api.ResalePayment{}, err
	}
	return s.settle(ctx, p)
}

// Вызов платёжного провайдера всегда за пределами транзакции билета.
func (s *Resale) settle(ctx context.Context, p purchase) (api.ResalePayment, error) {
	if p.Status != "pending" {
		return p.ResalePayment, nil
	}
	charge, err := s.payments.Charge(ctx, api.ChargeRequest{Resale: true, OrderID: p.ID, UserID: p.buyer, AmountMinor: p.price, IdempotencyKey: "resale:" + p.ID.String()})
	if err != nil {
		return p.ResalePayment, err
	}
	var result api.ResalePayment
	err = s.withTicket(ctx, p.ticket, func(tx pgx.Tx, t api.ResaleTicket) error {
		current, err := loadPurchase(ctx, tx, p.ID)
		if err != nil {
			return err
		}
		result = current.ResalePayment
		if result.Status != "pending" {
			return nil
		}
		result.Status = "declined"
		if charge.Succeeded {
			id, err := s.tickets.Transfer(ctx, tx, t, p.buyer, p.ID)
			if err != nil {
				return err
			}
			result.TicketID = &id
			result.Status = "completed"
		}
		tag, err := tx.Exec(ctx, `/* booking.finish_listing */ UPDATE resale_listings SET paying=false,closed=$3,buyer_id=NULL,reservation_id=NULL,reserved_until=NULL
   WHERE id=$1 AND reservation_id=$2 AND paying`, p.listing, p.ID, charge.Succeeded)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("booking: пропал резерв оплаты %s", p.ID)
		}
		_, err = tx.Exec(ctx, `/* booking.finish_purchase */ UPDATE resale_purchases SET status=$2,new_ticket_id=$3 WHERE id=$1`, p.ID, result.Status, result.TicketID)
		return err
	})
	return result, err
}

// Несколько экземпляров могут восстанавливать сделки. Время следующей попытки
// даёт остальным платежам очереди продвинуться даже при постоянном сбое одного.
func (s *Resale) RunRecovery(ctx context.Context, logger *slog.Logger, providerDelay time.Duration) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		if err := s.recoverDue(ctx, providerDelay+10*time.Second); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "восстановление перепродажи", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (s *Resale) recoverDue(ctx context.Context, timeout time.Duration) error {
	rows, err := s.pool.Query(ctx, `/* booking.claim_purchases */ UPDATE resale_purchases SET retry_at=clock_timestamp()+interval '5 seconds'
 WHERE id IN (SELECT id FROM resale_purchases WHERE status='pending' AND retry_at<=clock_timestamp()
 ORDER BY retry_at LIMIT 16 FOR UPDATE SKIP LOCKED) RETURNING id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	var batchErr error
	for _, id := range ids {
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		p, err := loadPurchase(stepCtx, s.pool, id)
		if err == nil {
			_, err = s.settle(stepCtx, p)
		}
		cancel()
		if err != nil {
			batchErr = errors.Join(batchErr, fmt.Errorf("попытка %s: %w", id, err))
		}
	}
	return batchErr
}
