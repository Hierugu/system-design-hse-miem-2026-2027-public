package domain

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
)

func TestCheckListing(t *testing.T) {
	owner := uuid.New()
	ticket := api.ResaleTicket{OwnerID: owner, FaceValueMinor: 500000, TransferLimit: 3}
	for _, tc := range []struct {
		name  string
		owner uuid.UUID
		price int64
		want  error
	}{
		{"номинал", owner, 500000, nil}, {"дороже", owner, 500001, api.ErrResalePrice}, {"нулевая цена", owner, 0, api.ErrResalePrice}, {"чужой билет", uuid.New(), 450000, api.ErrResaleOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckListing(ticket, tc.owner, tc.price); !errors.Is(err, tc.want) {
				t.Fatalf("получили %v, ожидали %v", err, tc.want)
			}
		})
	}
	ticket.Used = true
	if err := CheckListing(ticket, owner, 1); !errors.Is(err, api.ErrResaleConflict) {
		t.Fatal(err)
	}
}
