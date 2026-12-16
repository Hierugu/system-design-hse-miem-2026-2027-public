package pg_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	bookinghttp "github.com/nikolaysavelev/soldout/internal/booking/adapters/http"
	bookingpg "github.com/nikolaysavelev/soldout/internal/booking/adapters/pg"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
	ticketpg "github.com/nikolaysavelev/soldout/internal/ticketing/adapters/pg"
	ticketapp "github.com/nikolaysavelev/soldout/internal/ticketing/app"
	"github.com/nikolaysavelev/soldout/migrations"
)

func newResaleTestDB(t *testing.T) (context.Context, string, *db.Pool) {
	t.Helper()
	if testing.Short() {
		t.Skip("интеграционный тест с PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("soldout"), tcpostgres.WithUsername("soldout"), tcpostgres.WithPassword("soldout"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pgc.Terminate(context.Background()) })
	url, err := pgc.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}

	pool, err := db.NewPool(ctx, url, db.PoolOptions{MaxConns: 24}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return ctx, url, pool
}

func TestResaleEntryAndReservation(t *testing.T) {
	ctx, url, pool := newResaleTestDB(t)
	legacy := makeLegacyTicket(t, ctx, url, pool)
	if err := db.Migrate(ctx, url+"&soldout.resale_limit=7", nil); err != nil {
		t.Fatal(err)
	}
	t.Run("восстановление до списания", func(t *testing.T) { testRecoveryBeforeDebit(t, ctx, pool) })
	t.Run("области ключей оплат", func(t *testing.T) { testPaymentScopes(t, ctx, pool) })
	t.Run("общая квота", func(t *testing.T) { testSharedQuota(t, ctx, pool) })
	t.Run("отказ, повторы и лимит", func(t *testing.T) { testResalePaymentOutcomes(t, ctx, pool) })
	t.Run("восстановление после списания", func(t *testing.T) { testResaleCrash(t, ctx, pool, url) })
	t.Run("миграция оплаты и замены из 0023", func(t *testing.T) {
		var order, purchase uuid.UUID
		if err := pool.QueryRow(ctx, "SELECT order_id,resale_purchase_id FROM tickets WHERE id=$1", legacy.replacement).Scan(&order, &purchase); err != nil || order != legacy.order || purchase != legacy.purchase {
			t.Fatalf("происхождение: %v %v %v", order, purchase, err)
		}
		var primary, secondary int64
		if err := pool.QueryRow(ctx, "SELECT a.amount_minor,b.amount_minor FROM payments a,payments b WHERE a.order_id=$1 AND NOT a.resale AND b.order_id=$2 AND b.resale", legacy.order, legacy.purchase).Scan(&primary, &secondary); err != nil || primary != 24690 || secondary != 9000 {
			t.Fatalf("суммы: %d %d %v", primary, secondary, err)
		}
	})
	t.Run("миграция билета из lesson-5", func(t *testing.T) {
		var owner uuid.UUID
		var face, limit int64
		if err := pool.QueryRow(ctx, "SELECT owner_id,face_value_minor,transfer_limit FROM tickets WHERE id=$1", legacy.id).Scan(&owner, &face, &limit); err != nil {
			t.Fatal(err)
		}
		if owner != legacy.owner || face != 12345 || limit != 7 {
			t.Fatalf("владелец=%v номинал=%d лимит=%d", owner, face, limit)
		}
		resale := bookingpg.NewResale(pool, ticketpg.New(pool), time.Minute, fakePayment{})
		if err := resale.List(ctx, legacy.id, uuid.New(), owner, face); err != nil {
			t.Fatal(err)
		}
	})

	repo := ticketpg.New(pool)
	issuer := ticketapp.New(repo, slog.Default(), 3)
	router := chi.NewRouter()
	bookinghttp.MountResale(router, bookingpg.NewResale(pool, repo, 5*time.Minute, fakePayment{}))
	request := func(method, path, body string) int {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx))
		return w.Code
	}
	owner, buyer := uuid.New(), uuid.New()
	buyerBody := fmt.Sprintf(`{"user_id":"%s"}`, buyer)
	offerBody := fmt.Sprintf(`{"user_id":"%s","price_minor":450000}`, owner)
	type fixture struct {
		ticket, listing uuid.UUID
		path, scan      string
	}
	offer := func(t *testing.T) fixture {
		t.Helper()
		order := uuid.New()
		if err := issuer.Issue(ctx, api.IssueRequest{OrderID: order, EventID: uuid.New(), SeatIDs: []int64{12}, UserID: owner, FaceValueMinor: 500000}); err != nil {
			t.Fatal(err)
		}
		tickets, err := issuer.ListByOrders(ctx, []uuid.UUID{order})
		if err != nil || len(tickets) != 1 {
			t.Fatalf("выдача: %v %v", tickets, err)
		}
		f := fixture{ticket: tickets[0].ID, listing: uuid.New(), scan: fmt.Sprintf(`{"code":"%s"}`, tickets[0].Code)}
		f.path = fmt.Sprintf("/v1/tickets/%s/listings/%s", f.ticket, f.listing)
		for range 2 {
			if got := request("PUT", f.path, offerBody); got != 204 {
				t.Fatalf("выставление: HTTP %d", got)
			}
		}
		return f
	}
	const gate = "/v1/tickets/admit"
	t.Run("одновременные запросы", func(t *testing.T) {
		f := offer(t)
		// Держим билет третьей транзакцией до появления обоих запросов в очереди PostgreSQL.
		blocker, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback(ctx)
		if _, err = blocker.Exec(ctx, "SELECT id FROM tickets WHERE id=$1 FOR UPDATE", f.ticket); err != nil {
			t.Fatal(err)
		}
		scanResult, reserveResult := make(chan int, 1), make(chan int, 1)
		go func() { scanResult <- request("POST", gate, f.scan) }()
		go func() { reserveResult <- request("POST", f.path+"/reserve", buyerBody) }()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var waiting int
			if err = pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE '/* ticketing.lock_%'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting == 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("до снятия блокировки ждали %d запросов, ожидалось 2", waiting)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err = blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		scan, reserve := <-scanResult, <-reserveResult
		var used, closed, reservedByBuyer bool
		err = pool.QueryRow(ctx, `SELECT t.used_at IS NOT NULL,l.closed,coalesce(l.buyer_id=$2 AND l.reserved_until>clock_timestamp(),false)
   FROM tickets t JOIN resale_listings l ON l.ticket_id=t.id WHERE l.id=$1`, f.listing, buyer).Scan(&used, &closed, &reservedByBuyer)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case scan == 204 && reserve == 409 && used && closed && !reservedByBuyer:
		case scan == 409 && reserve == 200 && !used && !closed && reservedByBuyer:
		default:
			t.Fatalf("проход=%d резерв=%d использован=%v закрыто=%v резерв Бориса=%v", scan, reserve, used, closed, reservedByBuyer)
		}
		t.Logf("2 запроса ждали один билет: проход HTTP %d, резерв HTTP %d", scan, reserve)
	})
	t.Run("устаревшая отмена", func(t *testing.T) {
		f := offer(t)
		svc := bookingpg.NewResale(pool, repo, time.Minute, fakePayment{})
		first, err := svc.Reserve(ctx, f.ticket, f.listing, buyer)
		if err != nil {
			t.Fatal(err)
		}
		cancelReservation := func(id uuid.UUID) int {
			req := httptest.NewRequest("DELETE", f.path+"/reserve?reservation_id="+id.String(), strings.NewReader(buyerBody)).WithContext(ctx)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w.Code
		}
		if code := cancelReservation(first.ID); code != 204 {
			t.Fatalf("отмена первого резерва: %d", code)
		}
		second, err := svc.Reserve(ctx, f.ticket, f.listing, buyer)
		if err != nil || first.ID == second.ID {
			t.Fatalf("второй резерв: %+v %v", second, err)
		}
		code := cancelReservation(first.ID)
		scan := request("POST", gate, f.scan)
		if code != 409 || scan != 409 {
			t.Fatalf("устаревшая отмена HTTP %d, проход HTTP %d; ожидались 409 и 409", code, scan)
		}
		if got, err := svc.Reserve(ctx, f.ticket, f.listing, buyer); err != nil || got.ID != second.ID {
			t.Fatalf("потерян второй резерв: %+v %v", got, err)
		}
	})
	t.Run("проход первым", func(t *testing.T) {
		f := offer(t)
		if request("POST", gate, f.scan) != 204 || request("POST", f.path+"/reserve", buyerBody) != 409 || request("POST", gate, f.scan) != 409 {
			t.Fatal("после прохода нельзя резервировать билет или пройти повторно")
		}
	})
	t.Run("резерв первым и отмена", func(t *testing.T) {
		f := offer(t)
		if request("POST", f.path+"/reserve", buyerBody) != 200 || request("POST", gate, f.scan) != 409 {
			t.Fatal("резерв должен блокировать проход")
		}
		var current uuid.UUID
		if err := pool.QueryRow(ctx, "SELECT reservation_id FROM resale_listings WHERE id=$1", f.listing).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if request("DELETE", f.path+"/reserve", buyerBody) != 400 {
			t.Fatal("для отмены обязателен ID резерва")
		}
		if request("DELETE", f.path+"/reserve?reservation_id="+current.String(), buyerBody) != 204 || request("POST", gate, f.scan) != 204 {
			t.Fatal("после отмены покупателем проход должен открыться")
		}
	})
	t.Run("истечение и снятие", func(t *testing.T) {
		f := offer(t)
		seller := fmt.Sprintf(`{"user_id":"%s"}`, owner)
		if request("POST", f.path+"/reserve", buyerBody) != 200 || request("DELETE", f.path, seller) != 409 {
			t.Fatal("снятие во время резерва")
		}
		if _, err := pool.Exec(ctx, "UPDATE resale_listings SET reserved_until=clock_timestamp() WHERE id=$1", f.listing); err != nil {
			t.Fatal(err)
		}
		if request("DELETE", f.path, seller) != 204 || request("DELETE", f.path, seller) != 204 || request("POST", gate, f.scan) != 204 {
			t.Fatal("снятие после истечения резерва")
		}
		if request("PUT", f.path, offerBody) != 409 {
			t.Fatal("закрытое объявление нельзя открыть повтором PUT")
		}
	})
	t.Run("сто покупателей", func(t *testing.T) {
		f := offer(t)
		start, results := make(chan struct{}), make(chan int, 100)
		for range 100 {
			go func() {
				<-start
				results <- request("POST", f.path+"/reserve", fmt.Sprintf(`{"user_id":"%s"}`, uuid.New()))
			}()
		}
		close(start)
		var wins int
		for range 100 {
			switch code := <-results; code {
			case 200:
				wins++
			case 409:
			default:
				t.Errorf("HTTP %d", code)
			}
		}
		if wins != 1 {
			t.Fatalf("ожидался один резерв, получили %d", wins)
		}
	})
}

type legacyTicket struct{ id, owner, order, purchase, replacement uuid.UUID }

func migrateLegacyBefore(t *testing.T, ctx context.Context, url, firstExcluded string) {
	t.Helper()
	previous := fstest.MapFS{}
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if name >= firstExcluded {
			continue
		}
		if strings.HasPrefix(name, "0022_") || strings.HasPrefix(name, "0023_") {
			continue
		}
		data, err := migrations.FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		previous[name] = &fstest.MapFile{Data: data}
	}
	// Оригинальные up-файлы из 7e08c45, до устранения конфликта с main.
	for _, name := range []string{"0022_resale.up.sql", "0023_resale_payments.up.sql"} {
		if name >= firstExcluded {
			continue
		}
		data, err := os.ReadFile("testdata/v4/" + name)
		if err != nil {
			t.Fatal(err)
		}
		previous[name] = &fstest.MapFile{Data: data}
	}
	if err = db.MigrateFS(ctx, url, previous, nil); err != nil {
		t.Fatal(err)
	}
}

// Первичные билеты создаются в схеме lesson-5, перепродажа второго места — в схеме 0023.
func makeLegacyTicket(t *testing.T, ctx context.Context, url string, pool *db.Pool) legacyTicket {
	t.Helper()
	migrateLegacyBefore(t, ctx, url, "0022")
	if err := db.Seed(ctx, pool, 3000, nil); err != nil {
		t.Fatal(err)
	}
	event := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	owner, orderID := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO orders(id,event_id,user_id,status,amount,idempotency_key) VALUES($1,$2,$3,'paid',246.90,'legacy-v4')`, orderID, event, owner); err != nil {
		t.Fatal(err)
	}
	for _, seat := range []int64{1, 2} {
		_, err := pool.Exec(ctx, `WITH h AS (INSERT INTO holds(id,event_id,seat_id,user_id,status,expires_at) VALUES(gen_random_uuid(),$1,$2,$3,'confirmed',now()) RETURNING id)
   INSERT INTO order_items(order_id,hold_id) SELECT $4,id FROM h`, event, seat, owner, orderID)
		if err != nil {
			t.Fatal(err)
		}
	}
	ticket := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO tickets(id,order_id,event_id,seat_id,code) VALUES ($1,$2,$3,1,'legacy-1'),(gen_random_uuid(),$2,$3,2,'legacy-2')`, ticket, orderID, event); err != nil {
		t.Fatal(err)
	}
	migrateLegacyBefore(t, ctx, url+"&soldout.resale_limit=7", "0024")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	purchase, replacement, buyer := uuid.New(), uuid.New(), uuid.New()
	exec("INSERT INTO payments (id,order_id,status,psp_ref,idempotency_key) VALUES(gen_random_uuid(),$1,'succeeded','primary-ref','legacy-primary'),(gen_random_uuid(),$2,'succeeded','resale-ref',$3)", orderID, purchase, "resale:"+purchase.String())
	exec("INSERT INTO resale_psp_ledger VALUES($1,9000,true,'resale-ref','')", purchase)
	exec(`WITH prev AS (UPDATE tickets SET revoked_at=now() WHERE order_id=$1 AND seat_id=2 RETURNING *)
 INSERT INTO tickets(id,order_id,event_id,seat_id,owner_id,face_value_minor,transfer_limit,transfer_no,code,previous_ticket_id)
 SELECT $2,$3,event_id,seat_id,$4,face_value_minor,transfer_limit,1,'legacy-new',id FROM prev`, orderID, replacement, purchase, buyer)
	exec(`WITH listing AS (
 INSERT INTO resale_listings(id,ticket_id,price_minor,closed)
 SELECT gen_random_uuid(),previous_ticket_id,9000,true FROM tickets WHERE id=$1 RETURNING id)
 INSERT INTO resale_purchases(id,listing_id,event_id,seller_id,buyer_id,price_minor,status,new_ticket_id)
 SELECT $2,id,$3,$4,$5,9000,'completed',$1 FROM listing`, replacement, purchase, event, owner, buyer)
	return legacyTicket{id: ticket, owner: owner, order: orderID, purchase: purchase, replacement: replacement}
}
