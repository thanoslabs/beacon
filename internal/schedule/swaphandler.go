package schedule

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/api"
)

// periodRequest is a period in the body of a request.
type periodRequest struct {
	StartsAt *time.Time `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
}

// period returns the period; what is missing is a zero time.
func (p periodRequest) period() Period {
	var out Period
	if p.StartsAt != nil {
		out.StartsAt = *p.StartsAt
	}
	if p.EndsAt != nil {
		out.EndsAt = *p.EndsAt
	}
	return out
}

// swapRequest is the body of a request to offer a shift.
type swapRequest struct {
	periodRequest
	OfferedTo    *string        `json:"offered_to"`
	ReturnWithin *periodRequest `json:"return_within"`
	Reason       string         `json:"reason"`
}

// acceptRequest is the body of a request to accept one. It may be left out.
type acceptRequest struct {
	Return *periodRequest `json:"return"`
}

const (
	swapExample   = `the body must be JSON such as {"starts_at": "2026-12-28T09:00:00Z", "ends_at": "2027-01-04T09:00:00Z", "offered_to": "grace@example.com"}; times are in RFC 3339 form`
	acceptExample = `the body must be empty, or JSON such as {"return": {"starts_at": "2027-01-04T09:00:00Z", "ends_at": "2027-01-11T09:00:00Z"}}; times are in RFC 3339 form`
)

// decode reads the body of a request about a swap, and answers when it
// cannot. optional accepts a request without a body.
func (h *Handler) decode(w http.ResponseWriter, r *http.Request, into any, optional bool, example string) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(into)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil, optional && errors.Is(err, io.EOF):
		return true
	case errors.As(err, &tooLarge):
		h.fail(w, r, http.StatusRequestEntityTooLarge, "", "the body is larger than 16 KiB")
	default:
		h.fail(w, r, http.StatusBadRequest, "", example)
	}
	return false
}

// failSwap answers for an error of the store.
func (h *Handler) failSwap(w http.ResponseWriter, r *http.Request, what string, err error) {
	var (
		bad     *Error
		refused *Refused
	)
	switch {
	case errors.Is(err, ErrNotFound):
		h.fail(w, r, http.StatusNotFound, "", "no such schedule")
	case errors.Is(err, ErrSwapNotFound):
		h.fail(w, r, http.StatusNotFound, "", "no such swap")
	case errors.As(err, &bad):
		h.fail(w, r, http.StatusBadRequest, bad.Field, bad.Msg)
	case errors.As(err, &refused) && refused.State:
		h.fail(w, r, http.StatusConflict, "", refused.Msg)
	case errors.As(err, &refused):
		h.fail(w, r, http.StatusForbidden, "", refused.Msg)
	default:
		h.internal(w, r, what, err)
	}
}

// logSwap records who did what to a swap.
func (h *Handler) logSwap(r *http.Request, msg string, swap Swap, by access.Principal) {
	h.logger.InfoContext(r.Context(), msg, slog.String("swap_id", swap.ID), slog.String("schedule", swap.Schedule), slog.String("offered_by", swap.OfferedBy),
		slog.Time("starts_at", swap.StartsAt), slog.Time("ends_at", swap.EndsAt), slog.Bool("with_return", swap.Return != nil),
		slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
}

func (h *Handler) listSwaps(w http.ResponseWriter, r *http.Request) {
	var past bool
	switch r.URL.Query().Get("past") {
	case "", "false":
	case "true":
		past = true
	default:
		h.fail(w, r, http.StatusBadRequest, "past", "must be true or false")
		return
	}
	by, _ := access.FromContext(r.Context())
	swaps, err := h.store.Swaps(r.Context(), r.PathValue("name"), past, by)
	if err != nil {
		h.failSwap(w, r, "list swaps", err)
		return
	}
	page, next, field, problem, ok := api.Slice(swaps, r.URL.Query())
	if !ok {
		h.fail(w, r, http.StatusBadRequest, field, problem)
		return
	}
	h.write(w, r, http.StatusOK, struct {
		Swaps      []Swap `json:"swaps"`
		NextCursor string `json:"next_cursor,omitempty"`
	}{page, next})
}

func (h *Handler) offerSwap(w http.ResponseWriter, r *http.Request) {
	var req swapRequest
	if !h.decode(w, r, &req, false, swapExample) {
		return
	}
	n := NewSwap{Schedule: r.PathValue("name"), Period: req.period(), Reason: req.Reason}
	if req.OfferedTo != nil {
		n.OfferedTo = *req.OfferedTo
	}
	if req.ReturnWithin != nil {
		within := req.ReturnWithin.period()
		n.ReturnWithin = &within
	}
	by, _ := access.FromContext(r.Context())
	swap, err := h.store.OfferSwap(r.Context(), n, by)
	if err != nil {
		h.failSwap(w, r, "offer a shift", err)
		return
	}
	h.logSwap(r, "shift offered", swap, by)
	h.write(w, r, http.StatusCreated, swap)
}

func (h *Handler) acceptSwap(w http.ResponseWriter, r *http.Request) {
	var req acceptRequest
	if !h.decode(w, r, &req, true, acceptExample) {
		return
	}
	var in *Period
	if req.Return != nil {
		p := req.Return.period()
		in = &p
	}
	by, _ := access.FromContext(r.Context())
	swap, err := h.store.AcceptSwap(r.Context(), r.PathValue("name"), r.PathValue("id"), in, by)
	if err != nil {
		h.failSwap(w, r, "accept a shift", err)
		return
	}
	h.logSwap(r, "swap accepted", swap, by)
	h.write(w, r, http.StatusOK, swap)
}

func (h *Handler) cancelSwap(w http.ResponseWriter, r *http.Request) {
	by, _ := access.FromContext(r.Context())
	swap, changed, err := h.store.CancelSwap(r.Context(), r.PathValue("name"), r.PathValue("id"), by)
	if err != nil {
		h.failSwap(w, r, "cancel a swap", err)
		return
	}
	if changed {
		h.logSwap(r, "swap cancelled", swap, by)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
