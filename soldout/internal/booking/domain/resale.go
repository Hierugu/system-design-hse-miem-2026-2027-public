package domain

import (
	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
)

func CheckListing(ticket api.ResaleTicket, seller uuid.UUID, price int64) error {
	if ticket.OwnerID != seller {
		return api.ErrResaleOwner
	}
	if ticket.Used || ticket.Revoked || ticket.TransferNo >= ticket.TransferLimit {
		return api.ErrResaleConflict
	}
	if price <= 0 || price > ticket.FaceValueMinor {
		return api.ErrResalePrice
	}
	return nil
}
