package pg_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bookinghttp "github.com/nikolaysavelev/soldout/internal/booking/adapters/http"
	bookingpg "github.com/nikolaysavelev/soldout/internal/booking/adapters/pg"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	paymentpg "github.com/nikolaysavelev/soldout/internal/payment/adapters/pg"
	"github.com/nikolaysavelev/soldout/internal/payment/adapters/psp"
	paymentapp "github.com/nikolaysavelev/soldout/internal/payment/app"
	"github.com/nikolaysavelev/soldout/internal/payment/domain"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
	tickethttp "github.com/nikolaysavelev/soldout/internal/ticketing/adapters/http"
	ticketpg "github.com/nikolaysavelev/soldout/internal/ticketing/adapters/pg"
	ticketapp "github.com/nikolaysavelev/soldout/internal/ticketing/app"
)

// Падение сразу после durable commit у PSP, ещё до записи результата в payment.
type crashAfterDebit struct{ psp *psp.Durable }

func (p crashAfterDebit) Charge(ctx context.Context, id uuid.UUID, amount int64) (domain.PSPResult, error) {
	result, err := p.psp.Charge(ctx, id, amount)
	if err == nil && result.Succeeded {
		os.Exit(42)
	}
	return result, err
}

func TestResaleRecoveryProcess(t *testing.T) {
	mode := os.Getenv("V4_TEST_PROCESS")
	if mode == "" {
		t.Skip("дочерний процесс интеграционного теста")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, os.Getenv("V4_TEST_DSN"), db.PoolOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ticket := uuid.MustParse(os.Getenv("V4_TEST_TICKET"))
	listing := uuid.MustParse(os.Getenv("V4_TEST_LISTING"))
	reservation := uuid.MustParse(os.Getenv("V4_TEST_RESERVATION"))
	buyer := uuid.MustParse(os.Getenv("V4_TEST_BUYER"))
	// После рестарта новые списания отклонялись бы. Успех возможен только по сохранённой квитанции.
	// Восстановление должно прочитать квитанцию даже при долгом ожидании нового списания.
	var provider paymentapp.PSP = psp.NewDurable(pool, psp.New(1, time.Hour))
	if mode == "crash" {
		provider = crashAfterDebit{psp.NewDurable(pool, psp.New(0, 25*time.Millisecond))}
	}
	service := bookingpg.NewResale(pool, ticketpg.New(pool), time.Minute, paymentapp.New(provider, paymentpg.New(pool)))
	if mode == "crash" {
		_, err := service.Pay(ctx, ticket, listing, buyer, reservation)
		t.Fatalf("ожидалось аварийное завершение, получили %v", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); service.RunRecovery(ctx, slog.Default(), time.Hour) }()
	defer func() { cancel(); <-done }()
	for ctx.Err() == nil {
		result, err := service.PaymentStatus(ctx, ticket, listing, reservation)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status == "completed" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("сделка не восстановлена")
}

func testResaleCrash(t *testing.T, ctx context.Context, pool *db.Pool, dsn string) {
	t.Helper()
	owner, buyer, listing := uuid.New(), uuid.New(), uuid.New()
	ticketRepo := ticketpg.New(pool)
	issuer := ticketapp.New(ticketRepo, slog.Default(), 3)
	order, event := uuid.New(), uuid.New()
	if err := issuer.Issue(ctx, api.IssueRequest{OrderID: order, EventID: event, UserID: owner, SeatIDs: []int64{12}, FaceValueMinor: 500000}); err != nil {
		t.Fatal(err)
	}
	initial, err := issuer.ListByOwner(ctx, owner)
	if err != nil || len(initial) != 1 {
		t.Fatalf("первичный билет: %v %v", initial, err)
	}
	old := initial[0]
	if old.OrderID != order || old.ResalePurchaseID != nil {
		t.Fatalf("первичный билет: %+v", old)
	}
	gateway := paymentapp.New(psp.NewDurable(pool, psp.New(0, 0)), paymentpg.New(pool))
	service := bookingpg.NewResale(pool, ticketRepo, time.Minute, gateway)
	if err = service.List(ctx, old.ID, listing, owner, 450000); err != nil {
		t.Fatal(err)
	}
	reservation, err := service.Reserve(ctx, old.ID, listing, buyer)
	if err != nil {
		t.Fatal(err)
	}
	child := func(mode string) error {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestResaleRecoveryProcess$")
		cmd.Env = append(os.Environ(), "V4_TEST_PROCESS="+mode, "V4_TEST_DSN="+dsn, "V4_TEST_TICKET="+old.ID.String(), "V4_TEST_LISTING="+listing.String(), "V4_TEST_BUYER="+buyer.String(), "V4_TEST_RESERVATION="+reservation.ID.String())
		output, err := cmd.CombinedOutput()
		if err != nil && mode != "crash" {
			t.Logf("%s", output)
		}
		return err
	}
	var exited *exec.ExitError
	if err = child("crash"); !errors.As(err, &exited) || exited.ExitCode() != 42 {
		t.Fatalf("дочерний процесс: %v", err)
	}
	var initialRef string
	var amount int64
	if err = pool.QueryRow(ctx, `SELECT reference,amount_minor FROM resale_psp_ledger WHERE attempt_id=$1 AND succeeded`, reservation.ID).Scan(&initialRef, &amount); err != nil || amount != 450000 {
		t.Fatalf("списание до сбоя: %d %v", amount, err)
	}
	p, err := service.PaymentStatus(ctx, old.ID, listing, reservation.ID)
	if err != nil || p.Status != "pending" || p.TicketID != nil {
		t.Fatalf("после сбоя: %+v %v", p, err)
	}
	if got, err := issuer.ListByOwner(ctx, buyer); err != nil || len(got) != 0 {
		t.Fatalf("билет выдан до восстановления: %v %v", got, err)
	}
	if _, err = pool.Exec(ctx, "UPDATE resale_listings SET reserved_until=now()-interval '1 minute' WHERE id=$1", listing); err != nil {
		t.Fatal(err)
	}
	if err = service.Admit(ctx, old.Code); !errors.Is(err, api.ErrResaleConflict) {
		t.Fatalf("проход при незавершённой оплате: %v", err)
	}
	if _, err = service.Reserve(ctx, old.ID, listing, uuid.New()); !errors.Is(err, api.ErrResaleConflict) {
		t.Fatalf("повторная продажа: %v", err)
	}
	if err = child("recover"); err != nil {
		t.Fatal(err)
	}

	p, err = service.PaymentStatus(ctx, old.ID, listing, reservation.ID)
	if err != nil || p.Status != "completed" || p.TicketID == nil {
		t.Fatalf("после рестарта: %+v %v", p, err)
	}
	router := chi.NewRouter()
	bookinghttp.MountResale(router, service)
	tickethttp.New(issuer).Mount(router)
	for range 2 {
		w := httptest.NewRecorder()
		path := fmt.Sprintf("/v1/tickets/%s/listings/%s/payments/%s", old.ID, listing, reservation.ID)
		router.ServeHTTP(w, httptest.NewRequest("PUT", path, strings.NewReader(fmt.Sprintf(`{"user_id":"%s"}`, buyer))))
		var again api.ResalePayment
		if err = json.Unmarshal(w.Body.Bytes(), &again); err != nil || w.Code != 200 || again.TicketID == nil || *again.TicketID != *p.TicketID {
			t.Fatalf("повтор оплаты: %d %s", w.Code, w.Body.String())
		}
	}
	lookup := httptest.NewRecorder()
	router.ServeHTTP(lookup, httptest.NewRequest("GET", "/v1/resale-purchases/"+reservation.ID.String(), nil))
	var purchase api.ResalePayment
	if err = json.Unmarshal(lookup.Body.Bytes(), &purchase); err != nil || lookup.Code != 200 || purchase.ID != reservation.ID || purchase.TicketID == nil || *purchase.TicketID != *p.TicketID {
		t.Fatalf("ссылка на покупку: %d %+v %v", lookup.Code, purchase, err)
	}
	for user, want := range map[uuid.UUID]int{owner: 0, buyer: 1} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/v1/users/"+user.String()+"/tickets", nil))
		var body struct {
			Tickets []struct {
				ID         uuid.UUID
				OrderID    uuid.UUID `json:"order_id"`
				PurchaseID uuid.UUID `json:"resale_purchase_id"`
				Code       string
			}
		}
		if err = json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || len(body.Tickets) != want {
			t.Fatalf("билеты: %s %v", w.Body.String(), err)
		}
		if want == 1 && (body.Tickets[0].ID != *p.TicketID || body.Tickets[0].Code == old.Code || body.Tickets[0].OrderID != order || body.Tickets[0].PurchaseID != reservation.ID) {
			t.Fatal("неверный новый билет")
		}
	}
	if err = service.Admit(ctx, old.Code); !errors.Is(err, api.ErrResaleConflict) {
		t.Fatalf("старый код: %v", err)
	}
	var receipts, payments, issued, current, revoked int
	var finalRef string
	err = pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM resale_psp_ledger WHERE attempt_id=$1 AND succeeded),
 (SELECT count(*) FROM payments WHERE order_id=$1 AND status='succeeded'),
 (SELECT psp_ref FROM payments WHERE order_id=$1),
 count(*) FILTER(WHERE previous_ticket_id=$2 AND face_value_minor=500000 AND transfer_no=1),
 count(*) FILTER(WHERE revoked_at IS NULL),count(*) FILTER(WHERE revoked_at IS NOT NULL)
 FROM tickets WHERE event_id=$3 AND seat_id=12`, reservation.ID, old.ID, event).Scan(&receipts, &payments, &finalRef, &issued, &current, &revoked)
	if err != nil || receipts != 1 || payments != 1 || finalRef != initialRef || issued != 1 || current != 1 || revoked != 1 {
		t.Fatalf("PSP=%d payments=%d новый=%d текущих=%d аннулировано=%d ошибка=%v", receipts, payments, issued, current, revoked, err)
	}
	t.Logf("после рестарта и двух повторов: списаний=%d, новых билетов=%d, текущих=%d, аннулировано=%d", receipts, issued, current, revoked)
}

// Один и тот же текст ключа допустим в двух независимых областях хранения.
func testPaymentScopes(t *testing.T, ctx context.Context, pool *db.Pool) {
	repo := paymentpg.New(pool)
	key := uuid.NewString()
	for _, resale := range []bool{false, true} {
		order := uuid.New()
		pay := domain.NewPayment(order, key, domain.PSPResult{Succeeded: true, Ref: order.String()}, time.Now())
		pay.Resale, pay.AmountMinor = resale, 450000
		if err := repo.Insert(ctx, pay); err != nil {
			t.Fatal(err)
		}
	}
	primary, err := repo.GetByKey(ctx, key, false)
	if err != nil {
		t.Fatal(err)
	}
	secondary, err := repo.GetByKey(ctx, key, true)
	if err != nil || secondary.OrderID == primary.OrderID || secondary.PSPRef == primary.PSPRef {
		t.Fatalf("независимые платежи: %+v %+v %v", primary, secondary, err)
	}
}

func testResalePaymentOutcomes(t *testing.T, ctx context.Context, pool *db.Pool) {
	owner := uuid.New()
	repo := ticketpg.New(pool)
	issuer := ticketapp.New(repo, slog.Default(), 3)
	if err := issuer.Issue(ctx, api.IssueRequest{OrderID: uuid.New(), EventID: uuid.New(), UserID: owner, SeatIDs: []int64{12}, FaceValueMinor: 500000}); err != nil {
		t.Fatal(err)
	}
	tickets, err := issuer.ListByOwner(ctx, owner)
	if err != nil || len(tickets) != 1 {
		t.Fatalf("выдано %d билетов: %v", len(tickets), err)
	}
	ticket := tickets[0].ID
	newService := func(fail float64) *bookingpg.Resale {
		return bookingpg.NewResale(pool, repo, time.Minute, paymentapp.New(psp.NewDurable(pool, psp.New(fail, 25*time.Millisecond)), paymentpg.New(pool)))
	}
	service, declining := newService(0), newService(1)
	for transfer := 1; transfer <= 3; transfer++ {
		id, buyer := uuid.New(), uuid.New()
		if err := service.List(ctx, ticket, id, owner, 450000); err != nil {
			t.Fatal(err)
		}
		reservation, err := service.Reserve(ctx, ticket, id, buyer)
		if err != nil {
			t.Fatal(err)
		}
		if transfer == 1 {
			for range 2 {
				denied, err := declining.Pay(ctx, ticket, id, buyer, reservation.ID)
				if err != nil || denied.Status != "declined" || denied.TicketID != nil {
					t.Fatalf("отказ: %+v %v", denied, err)
				}
			}
			next, err := service.Reserve(ctx, ticket, id, buyer)
			if err != nil || next.ID == reservation.ID {
				t.Fatalf("новый резерв после отказа: %+v %v", next, err)
			}
			reservation = next
		}
		type response struct {
			p   api.ResalePayment
			err error
		}
		start := make(chan struct{})
		replies := make(chan response, 5)
		for range 5 {
			go func() {
				<-start
				p, e := service.Pay(ctx, ticket, id, buyer, reservation.ID)
				replies <- response{p, e}
			}()
		}
		close(start)
		var next uuid.UUID
		for range 5 {
			r := <-replies
			if r.err != nil || r.p.Status != "completed" || r.p.TicketID == nil {
				t.Fatalf("передача: %+v %v", r.p, r.err)
			}
			if next != uuid.Nil && next != *r.p.TicketID {
				t.Fatal("повторы вернули разные билеты")
			}
			next = *r.p.TicketID
		}
		ticket, owner = next, buyer
	}
	if err := service.List(ctx, ticket, uuid.New(), owner, 300000); !errors.Is(err, api.ErrResaleConflict) {
		t.Fatalf("четвёртая продажа: %v", err)
	}
}

type unavailableProvider struct{}

func (unavailableProvider) Charge(context.Context, api.ChargeRequest) (api.ChargeResult, error) {
	return api.ChargeResult{}, context.DeadlineExceeded
}

func testRecoveryBeforeDebit(t *testing.T, ctx context.Context, pool *db.Pool) {
	repo := ticketpg.New(pool)
	owner, buyer, event, listing := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	issuer := ticketapp.New(repo, slog.Default(), 3)
	if err := issuer.Issue(ctx, api.IssueRequest{OrderID: uuid.New(), EventID: event, UserID: owner, SeatIDs: []int64{12}, FaceValueMinor: 500000}); err != nil {
		t.Fatal(err)
	}
	ts, err := issuer.ListByOwner(ctx, owner)
	if err != nil || len(ts) != 1 {
		t.Fatalf("билет: %v %v", ts, err)
	}
	id := ts[0].ID
	interrupted := bookingpg.NewResale(pool, repo, time.Minute, unavailableProvider{})
	if err = interrupted.List(ctx, id, listing, owner, 450000); err != nil {
		t.Fatal(err)
	}
	r, err := interrupted.Reserve(ctx, id, listing, buyer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = interrupted.Pay(ctx, id, listing, buyer, r.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("потеря ответа: %v", err)
	}
	var receipts int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM resale_psp_ledger WHERE attempt_id=$1", r.ID).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("квитанций до восстановления: %d %v", receipts, err)
	}
	const delay = 11 * time.Second
	service := bookingpg.NewResale(pool, repo, time.Minute, paymentapp.New(psp.NewDurable(pool, psp.New(0, delay)), paymentpg.New(pool)))
	worker, cancel := context.WithTimeout(ctx, 20*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); service.RunRecovery(worker, slog.Default(), delay) }()
	defer func() { cancel(); <-done }()
	for worker.Err() == nil {
		p, err := service.PaymentStatus(worker, id, listing, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if p.Status == "completed" && p.TicketID != nil {
			if err = pool.QueryRow(ctx, "SELECT count(*) FROM resale_psp_ledger WHERE attempt_id=$1 AND succeeded", r.ID).Scan(&receipts); err != nil || receipts != 1 {
				t.Fatalf("квитанций после восстановления: %d %v", receipts, err)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("покупка осталась незавершённой")
}
