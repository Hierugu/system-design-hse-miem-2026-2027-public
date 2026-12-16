package http

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/platform/httpx"
)

type listingEndpoint func(w http.ResponseWriter, r *http.Request, ticketID, listingID, userID uuid.UUID, price int64) error

func listingHandler(needsPrice bool, handle listingEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ticket, err := uuid.Parse(chi.URLParam(r, "ticket"))
		listing, listingErr := uuid.Parse(chi.URLParam(r, "listing"))
		var in struct {
			UserID     uuid.UUID `json:"user_id"`
			PriceMinor *int64    `json:"price_minor"`
		}
		if err != nil || listingErr != nil || listing == uuid.Nil || ticket == uuid.Nil {
			httpx.WriteError(w, r, httpx.NewError(400, "bad_request", "нужны UUID билета и объявления"))
			return
		}
		if err = httpx.Decode(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if in.UserID == uuid.Nil || (in.PriceMinor != nil) != needsPrice {
			httpx.WriteError(w, r, httpx.NewError(400, "bad_request", "проверьте user_id и поля запроса"))
			return
		}
		var price int64
		if in.PriceMinor != nil {
			price = *in.PriceMinor
		}
		if err = handle(w, r, ticket, listing, in.UserID, price); err != nil {
			writeResaleError(w, r, err)
		}
	}
}

func MountResale(r chi.Router, svc api.ResaleService) {
	const path = "/v1/tickets/{ticket}/listings/{listing}"
	r.Put(path, listingHandler(true, func(w http.ResponseWriter, r *http.Request, t, l, u uuid.UUID, price int64) error {
		if err := svc.List(r.Context(), t, l, u, price); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	r.Delete(path, listingHandler(false, func(w http.ResponseWriter, r *http.Request, t, l, u uuid.UUID, _ int64) error {
		if err := svc.Withdraw(r.Context(), t, l, u); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	r.Post(path+"/reserve", listingHandler(false, func(w http.ResponseWriter, r *http.Request, t, l, u uuid.UUID, _ int64) error {
		res, err := svc.Reserve(r.Context(), t, l, u)
		if err != nil {
			return err
		}
		httpx.JSON(w, http.StatusOK, res)
		return nil
	}))
	r.Delete(path+"/reserve", listingHandler(false, func(w http.ResponseWriter, r *http.Request, t, l, u uuid.UUID, _ int64) error {
		id, err := uuid.Parse(r.URL.Query().Get("reservation_id"))
		if err != nil || id == uuid.Nil {
			return httpx.NewError(400, "bad_request", "нужен UUID отменяемого резерва")
		}
		if err := svc.CancelReservation(r.Context(), t, l, u, id); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	const paymentPath = path + "/payments/{reservation}"
	r.Put(paymentPath, listingHandler(false, func(w http.ResponseWriter, r *http.Request, ticket, listing, buyer uuid.UUID, _ int64) error {
		id, err := uuid.Parse(chi.URLParam(r, "reservation"))
		if err != nil || id == uuid.Nil {
			return httpx.NewError(400, "bad_request", "нужен UUID резерва")
		}
		result, err := svc.Pay(r.Context(), ticket, listing, buyer, id)
		if err != nil {
			return err
		}
		httpx.JSON(w, http.StatusOK, result)
		return nil
	}))
	r.Get("/v1/resale-purchases/{reservation}", func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "reservation"))
		if err != nil || id == uuid.Nil {
			httpx.WriteError(w, r, httpx.NewError(400, "bad_request", "нужен UUID покупки"))
			return
		}
		result, err := svc.Purchase(r.Context(), id)
		if err != nil {
			writeResaleError(w, r, err)
			return
		}
		httpx.JSON(w, http.StatusOK, result)
	})
	r.Get(paymentPath, func(w http.ResponseWriter, r *http.Request) {
		ticket, e1 := uuid.Parse(chi.URLParam(r, "ticket"))
		listing, e2 := uuid.Parse(chi.URLParam(r, "listing"))
		id, e3 := uuid.Parse(chi.URLParam(r, "reservation"))
		if e1 != nil || e2 != nil || e3 != nil {
			httpx.WriteError(w, r, httpx.NewError(400, "bad_request", "нужны UUID билета, объявления и резерва"))
			return
		}
		result, err := svc.PaymentStatus(r.Context(), ticket, listing, id)
		if err != nil {
			writeResaleError(w, r, err)
			return
		}
		httpx.JSON(w, 200, result)
	})
	r.Post("/v1/tickets/admit", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code string `json:"code"`
		}
		if err := httpx.Decode(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if in.Code == "" {
			httpx.WriteError(w, r, httpx.NewError(400, "bad_request", "нужен код билета"))
			return
		}
		if err := svc.Admit(r.Context(), in.Code); err != nil {
			writeResaleError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func writeResaleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, api.ErrResaleNotFound):
		err = httpx.Wrap(404, "resale_not_found", err)
	case errors.Is(err, api.ErrResaleConflict), errors.Is(err, api.ErrIdempotencyConflict):
		err = httpx.Wrap(409, "resale_conflict", err)
	case errors.Is(err, api.ErrResaleOwner):
		err = httpx.Wrap(403, "resale_owner", err)
	case errors.Is(err, api.ErrHoldLimit):
		err = httpx.Wrap(422, "hold_limit", err)
	case errors.Is(err, api.ErrResalePrice):
		err = httpx.Wrap(422, "resale_price", err)
	}
	httpx.WriteError(w, r, err)
}
