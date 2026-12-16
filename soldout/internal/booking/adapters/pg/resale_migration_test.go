package pg_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

// Проверяем штатный запуск мигратора и его повтор после успешного обновления.
func upgradeV4(t *testing.T, ctx context.Context, url string, pool *db.Pool) {
	t.Helper()
	for range 2 {
		if err := db.Migrate(ctx, url, nil); err != nil {
			t.Fatal(err)
		}
	}
	var version int
	var dirty, ready bool
	err := pool.QueryRow(ctx, `SELECT version,dirty,
 EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
 AND table_name='catalog_seat_state' AND column_name='hold_id' AND data_type='uuid')
 AND to_regclass('resale_purchases') IS NOT NULL FROM schema_migrations`).Scan(&version, &dirty, &ready)
	if err != nil || version < 26 || dirty || !ready {
		t.Fatalf("version=%d dirty=%v ready=%v: %v", version, dirty, ready, err)
	}
}

func TestV4MigrationPaths(t *testing.T) {
	t.Run("пустая база", func(t *testing.T) {
		ctx, url, pool := newResaleTestDB(t)
		upgradeV4(t, ctx, url, pool)
	})
	t.Run("V4 0022 с открытым резервом", func(t *testing.T) {
		ctx, url, pool := newResaleTestDB(t)
		migrateLegacyBefore(t, ctx, url, "0023")
		id, buyer := uuid.New(), uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO resale_listings(id,ticket_id,price_minor,buyer_id,reserved_until)
 VALUES($1,gen_random_uuid(),9000,$2,'2030-01-01T00:00:00Z')`, id, buyer); err != nil {
			t.Fatal(err)
		}
		upgradeV4(t, ctx, url, pool)
		var preserved bool
		err := pool.QueryRow(ctx, `SELECT buyer_id=$2 AND price_minor=9000 AND NOT closed AND NOT paying
 AND reservation_id IS NOT NULL AND reserved_until='2030-01-01T00:00:00Z' FROM resale_listings WHERE id=$1`, id, buyer).Scan(&preserved)
		if err != nil || !preserved {
			t.Fatalf("потерян резерв: %v", err)
		}
	})
	t.Run("V4 0025 с оплаченной перепродажей", func(t *testing.T) {
		ctx, url, pool := newResaleTestDB(t)
		makeLegacyTicket(t, ctx, url, pool)
		migrateLegacyBefore(t, ctx, url, "0026")
		var oldVersion int
		var oldCatalog bool
		if err := pool.QueryRow(ctx, `SELECT version, EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
 AND table_name='catalog_seat_state' AND column_name='hold_id') FROM schema_migrations`).Scan(&oldVersion, &oldCatalog); err != nil || oldVersion != 25 || oldCatalog {
			t.Fatalf("исходная схема: %d %v %v", oldVersion, oldCatalog, err)
		}
		tables := []string{"orders", "order_items", "holds", "tickets", "resale_listings", "resale_purchases", "payments", "resale_psp_ledger"}
		snapshot := func(table string) string {
			t.Helper()
			var rows string
			// Таблицы подготовленной сделки малы. Сравниваем все поля каждой строки.
			if err := pool.QueryRow(ctx, "SELECT jsonb_agg(to_jsonb(t) ORDER BY to_jsonb(t))::text FROM "+table+" t").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		before := make(map[string]string)
		for _, table := range tables {
			before[table] = snapshot(table)
		}
		upgradeV4(t, ctx, url, pool)
		for _, table := range tables {
			if snapshot(table) != before[table] {
				t.Errorf("после обновления изменились данные %s", table)
			}
		}
	})
}
