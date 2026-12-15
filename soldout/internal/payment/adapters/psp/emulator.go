// Package psp — эмулятор платёжного провайдера с управляемыми отказами и задержкой (fault-flags).
package psp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	mrand "math/rand/v2"
	"time"

	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/payment/domain"
	"github.com/nikolaysavelev/soldout/internal/platform/otel"
)

// Emulator — in-process PSP.
type Emulator struct {
	failRate float64
	delay    time.Duration
	rnd      func() float64
}

// New создаёт эмулятор: failRate ∈ [0,1] — доля отказов, delay — задержка ответа.
func New(failRate float64, delay time.Duration) *Emulator {
	return &Emulator{failRate: failRate, delay: delay, rnd: mrand.Float64}
}

// Charge — «списание»: ждёт delay (уважая ctx), затем отказывает с вероятностью failRate.
// Эмулятор in-process, но в трейсе это внешняя остановка: span psp.emulate показывает время «сна» провайдера.
func (e *Emulator) Charge(ctx context.Context, _ uuid.UUID, amountMinor int64) (domain.PSPResult, error) {
	if err := e.wait(ctx); err != nil {
		return domain.PSPResult{}, err
	}
	return e.outcome(amountMinor), nil
}

func (e *Emulator) wait(ctx context.Context) (err error) {
	_, span := otel.StartClient(ctx, "psp.emulate", otel.Int64("psp.delay_ms", e.delay.Milliseconds()))
	defer otel.End(span, &err)
	if e.delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(e.delay):
		}
	}
	return nil
}

func (e *Emulator) outcome(amountMinor int64) domain.PSPResult {
	if amountMinor <= 0 {
		return domain.PSPResult{Succeeded: false, Reason: "invalid_amount"}
	}
	if e.failRate > 0 && e.rnd() < e.failRate {
		return domain.PSPResult{Succeeded: false, Reason: "psp_declined"}
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return domain.PSPResult{Succeeded: true, Ref: "psp-" + hex.EncodeToString(b[:])}
}
