package main

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
	"github.com/testcontainers/testcontainers-go"
	pgcontainer "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestResaleInvariantViolations(t *testing.T) {
	if testing.Short() {
		t.Skip("интеграционный тест с PostgreSQL")
	}
	ctx := t.Context()
	c, err := pgcontainer.Run(ctx, "postgres:17-alpine", pgcontainer.WithDatabase("soldout"), pgcontainer.WithUsername("soldout"), pgcontainer.WithPassword("soldout"), testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	url, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Migrate(ctx, url, nil); err != nil {
		t.Fatal(err)
	}
	pool, err := db.NewPool(ctx, url, db.PoolOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = db.Seed(ctx, pool, 3000, nil); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string, want int) {
		t.Helper()
		for _, inv := range invariants {
			if inv.id == id {
				var n int
				if err := tx.QueryRow(ctx, inv.sql).Scan(&n); err != nil || n != want {
					t.Fatalf("%s: нарушений %d, ожидали %d, ошибка %v", id, n, want, err)
				}
				return
			}
		}
		t.Fatalf("нет проверки %s", id)
	}
	event := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	order, old, buyer, seller, listing, purchase, newTicket := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec("INSERT INTO orders(id,event_id,user_id,status,amount,idempotency_key) VALUES($1,$2,$3,'paid',100,'test')", order, event, seller)
	exec(`WITH h AS (INSERT INTO holds(id,event_id,seat_id,user_id,status,expires_at) VALUES(gen_random_uuid(),$1,1,$2,'confirmed',now()) RETURNING id)
 INSERT INTO order_items SELECT $3,id FROM h`, event, seller, order)
	check("I2", 1)
	exec(`INSERT INTO tickets(id,order_id,event_id,seat_id,owner_id,face_value_minor,transfer_limit,code,revoked_at)
 VALUES($1,$2,$3,1,$4,10000,3,'old',now())`, old, order, event, seller)
	check("I2", 1)
	exec(`INSERT INTO tickets(id,order_id,event_id,seat_id,owner_id,face_value_minor,transfer_limit,transfer_no,code,previous_ticket_id,resale_purchase_id)
 VALUES($1,$2,$3,1,$4,10000,3,1,'new',$5,$6)`, newTicket, order, event, buyer, old, purchase)
	check("I2", 0)
	check("I7", 1) // Билет-замена без покупки.
	exec("INSERT INTO resale_listings(id,ticket_id,price_minor,closed) VALUES($1,$2,9000,true)", listing, old)
	exec(`INSERT INTO resale_purchases(id,listing_id,event_id,buyer_id,seller_id,price_minor,status,new_ticket_id)
 VALUES($1,$2,$3,$4,$5,9000,'completed',$6)`, purchase, listing, event, buyer, seller, newTicket)
	check("I7", 1) // Выдача есть, списания нет.
	exec("INSERT INTO payments(id,order_id,status,psp_ref,idempotency_key,resale,amount_minor) VALUES(gen_random_uuid(),$1,'succeeded','ref',$2,true,9000)", purchase, "resale:"+purchase.String())
	check("I7", 1) // Внутренней записи недостаточно без квитанции PSP.
	exec("INSERT INTO resale_psp_ledger VALUES($1,9000,true,'ref','')", purchase)
	check("I7", 0)
}
