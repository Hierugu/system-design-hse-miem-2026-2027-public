package api

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

var (
	ErrResaleNotFound = errors.New("билет или объявление не найдено")
	ErrResaleConflict = errors.New("состояние билета или объявления изменилось")
	ErrResaleOwner    = errors.New("действие недоступно этому пользователю")
	ErrResalePrice    = errors.New("цена должна быть положительной и не выше номинала")
)

type ResaleTicket struct {
	ID, OwnerID, EventID                      uuid.UUID
	FaceValueMinor, TransferLimit, TransferNo int64
	Revoked                                   bool
	Used                                      bool
}

// Реализация ticketing использует ту же транзакцию, что и инициатор из booking.
type ResaleTickets interface {
	Transfer(ctx context.Context, tx db.DBTX, ticket ResaleTicket, buyerID, purchaseID uuid.UUID) (uuid.UUID, error)
	LockByID(context.Context, db.DBTX, uuid.UUID) (ResaleTicket, error)
	LockByCode(context.Context, db.DBTX, string) (ResaleTicket, error)
	MarkUsed(context.Context, db.DBTX, uuid.UUID) error
}

type Reservation struct {
	ID        uuid.UUID `json:"reservation_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ResalePayment struct {
	ID       uuid.UUID  `json:"reservation_id"`
	Status   string     `json:"status"`
	TicketID *uuid.UUID `json:"ticket_id,omitempty"`
}

type ResaleService interface {
	Pay(ctx context.Context, ticketID, listingID, buyerID, reservationID uuid.UUID) (ResalePayment, error)
	Purchase(ctx context.Context, id uuid.UUID) (ResalePayment, error)
	PaymentStatus(ctx context.Context, ticketID, listingID, reservationID uuid.UUID) (ResalePayment, error)
	List(ctx context.Context, ticketID, listingID, sellerID uuid.UUID, priceMinor int64) error
	Withdraw(ctx context.Context, ticketID, listingID, sellerID uuid.UUID) error
	Reserve(ctx context.Context, ticketID, listingID, buyerID uuid.UUID) (Reservation, error)
	CancelReservation(ctx context.Context, ticketID, listingID, buyerID, reservationID uuid.UUID) error
	Admit(context.Context, string) error
}
