package app

import (
	"context"
	"testing"

	"github.com/google/uuid"
	booking "github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/payment/api"
	"github.com/nikolaysavelev/soldout/internal/payment/domain"
)

type savedReceipt struct {
	Repository
	payment domain.Payment
}

func (r savedReceipt) GetByKey(context.Context, string, bool) (domain.Payment, error) {
	return r.payment, nil
}

func TestChargeRejectsUnrelatedReceipt(t *testing.T) {
	stored := domain.Payment{OrderID: uuid.New(), Status: api.Succeeded, AmountMinor: 450000, PSPRef: "test-receipt"}
	s := New(nil, savedReceipt{payment: stored})
	result, err := s.Charge(t.Context(), booking.ChargeRequest{OrderID: uuid.New(), AmountMinor: 450000, IdempotencyKey: "test-key"})
	if err == nil || result.Succeeded {
		t.Fatalf("ожидался отказ при несовпадении покупки, получено succeeded=%v, err=%v", result.Succeeded, err)
	}
}

func TestSavedReceiptBinding(t *testing.T) {
	id := uuid.New()
	p := domain.Payment{OrderID: id, Status: api.Succeeded, PSPRef: "test-receipt", AmountMinor: 450000, Resale: true}
	req := booking.ChargeRequest{OrderID: id, AmountMinor: p.AmountMinor, Resale: true}
	if got, err := savedResult(p, req); err != nil || got.PSPRef != p.PSPRef {
		t.Fatalf("повтор своей покупки: %+v %v", got, err)
	}
	req.AmountMinor++
	if _, err := savedResult(p, req); err != booking.ErrIdempotencyConflict {
		t.Fatalf("изменилась сумма: %v", err)
	}
	req.AmountMinor = p.AmountMinor
	req.Resale = false
	if _, err := savedResult(p, req); err != booking.ErrIdempotencyConflict {
		t.Fatalf("изменился тип покупки: %v", err)
	}
}
