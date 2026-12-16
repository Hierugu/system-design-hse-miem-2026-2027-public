package psp

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nikolaysavelev/soldout/internal/payment/domain"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

// Durable сохраняет списания учебного PSP независимо от транзакции booking.
// Commit в журнале провайдера — момент списания денег в эмуляторе.
type Durable struct {
	pool      *db.Pool
	simulator *Emulator
}

func NewDurable(pool *db.Pool, simulator *Emulator) *Durable {
	return &Durable{pool: pool, simulator: simulator}
}

func (p *Durable) Charge(ctx context.Context, id uuid.UUID, amount int64) (domain.PSPResult, error) {
	if p.simulator.delay > 0 {
		// После сбоя готовую квитанцию можно сразу вернуть покупателю.
		result, err := lookupReceipt(ctx, p.pool, id, amount)
		if !errors.Is(err, pgx.ErrNoRows) {
			return result, err
		}
		if err := p.simulator.wait(ctx); err != nil {
			return domain.PSPResult{}, err
		}
	}
	var result domain.PSPResult
	err := db.WithTx(ctx, p.pool, func(tx pgx.Tx) error {
		// Только попытки с одним ключом ждут результат друг друга.
		if _, err := tx.Exec(ctx, `/* psp.lock_attempt */ SELECT pg_advisory_xact_lock(hashtextextended('psp:' || $1::text,0))`, id.String()); err != nil {
			return err
		}
		// Пока мы ждали, тот же запрос мог уже зафиксировать списание.
		var err error
		result, err = lookupReceipt(ctx, tx, id, amount)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		result = p.simulator.outcome(amount)
		_, err = tx.Exec(ctx, `/* psp.record */ INSERT INTO resale_psp_ledger(attempt_id,amount_minor,succeeded,reference,reason) VALUES ($1,$2,$3,$4,$5)`, id, amount, result.Succeeded, result.Ref, result.Reason)
		return err
	})
	return result, err
}

func lookupReceipt(ctx context.Context, q db.DBTX, id uuid.UUID, amount int64) (domain.PSPResult, error) {
	var result domain.PSPResult
	var storedAmount int64
	err := q.QueryRow(ctx, `/* psp.lookup */ SELECT amount_minor,succeeded,reference,reason FROM resale_psp_ledger WHERE attempt_id=$1`, id).
		Scan(&storedAmount, &result.Succeeded, &result.Ref, &result.Reason)
	if err == nil && storedAmount != amount {
		return domain.PSPResult{}, fmt.Errorf("psp: изменилась сумма попытки %s", id)
	}
	return result, err
}
