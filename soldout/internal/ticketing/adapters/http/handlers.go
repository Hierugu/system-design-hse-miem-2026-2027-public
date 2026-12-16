// Package http — GET /v1/users/{id}/tickets.
package http

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/nikolaysavelev/soldout/internal/platform/httpx"
	"github.com/nikolaysavelev/soldout/internal/ticketing/api"
)

// Handler — хендлеры билетов. Используется текущий владелец, включая получателей перепродажи.
type Handler struct {
	svc api.Service
}

// New создаёт хендлеры.
func New(svc api.Service) *Handler {
	return &Handler{svc: svc}
}

// Mount регистрирует маршруты.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/v1/users/{id}/tickets", h.userTickets)
}

func (h *Handler) userTickets(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, httpx.NewError(http.StatusBadRequest, "bad_request", "id должен быть UUID"))
		return
	}
	tickets, err := h.svc.ListByOwner(r.Context(), userID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"tickets": tickets})
}
