package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/alert"
)

// NotesPath is where a note is edited and deleted.
const NotesPath = "/api/v1/notes"

// NoteStore is what the routes of notes need from the alert store.
type NoteStore interface {
	AddNote(ctx context.Context, n alert.NewNote) (alert.Note, error)
	EditNote(ctx context.Context, noteID, body string, by alert.Actor) (alert.Note, error)
	DeleteNote(ctx context.Context, noteID string, by alert.Actor, anyAuthor bool) error
	PurgeNote(ctx context.Context, noteID string, by alert.Actor) error
	AlertNotes(ctx context.Context, alertID string) ([]alert.Note, error)
	GroupNotes(ctx context.Context, groupID string) ([]alert.Note, error)
}

// Notes serves the notes on alerts and groups.
type Notes struct {
	logger *slog.Logger
	store  NoteStore
}

// NewNotes returns the handler of the routes of notes.
func NewNotes(logger *slog.Logger, store NoteStore) *Notes {
	return &Notes{logger: logger, store: store}
}

// Routes are the routes of notes. All but the purge are open to members,
// like the alerts they are on: whoever can see and act on an alert can write
// about it. Only the author of a note may edit it, and the author or an
// admin delete it, which the store decides. A purge, which erases what the
// timeline kept of a note, is for admins.
func (h *Notes) Routes() []access.Route {
	return []access.Route{
		{Pattern: "GET " + AlertsPath + "/{id}/notes", Level: access.Member, Handler: http.HandlerFunc(h.listOfAlert)},
		{Pattern: "POST " + AlertsPath + "/{id}/notes", Level: access.Member, Handler: h.add(false)},
		{Pattern: "GET " + GroupsPath + "/{id}/notes", Level: access.Member, Handler: http.HandlerFunc(h.listOfGroup)},
		{Pattern: "POST " + GroupsPath + "/{id}/notes", Level: access.Member, Handler: h.add(true)},
		{Pattern: "PATCH " + NotesPath + "/{id}", Level: access.Member, Handler: http.HandlerFunc(h.edit)},
		{Pattern: "DELETE " + NotesPath + "/{id}", Level: access.Member, Handler: http.HandlerFunc(h.remove)},
		{Pattern: "POST " + NotesPath + "/{id}/purge", Level: access.Admin, Handler: http.HandlerFunc(h.purge)},
	}
}

// NoteAction is what the person who asks may do to a note.
type NoteAction string

// The actions on a note.
const (
	NoteEdit   NoteAction = "edit"
	NoteDelete NoteAction = "delete"
	NotePurge  NoteAction = "purge"
)

// authorBody is who wrote a note.
type authorBody struct {
	Type alert.ActorType `json:"type"`
	ID   *string         `json:"id"`
	// Name is what the author was called when they wrote the note.
	Name *string `json:"name"`
	// Provider is the chat service the note was written from, or null.
	Provider *string `json:"provider"`
}

// noteBody is a note, as the API answers.
type noteBody struct {
	ID      string `json:"id"`
	GroupID string `json:"group_id"`
	// AlertID is null for a note on the whole group.
	AlertID   *string    `json:"alert_id"`
	Body      string     `json:"body"`
	Author    authorBody `json:"author"`
	CreatedAt time.Time  `json:"created_at"`
	EditedAt  *time.Time `json:"edited_at"`
	// Actions are what the person who asks may do: edit for the author,
	// delete for the author and admins, purge for admins.
	Actions []NoteAction `json:"actions"`
}

func noteOf(n alert.Note, p access.Principal) noteBody {
	by := actorOf(p)
	body := noteBody{
		ID: n.ID, GroupID: n.GroupID, AlertID: optional(n.AlertID), Body: n.Body, CreatedAt: n.CreatedAt.UTC(), EditedAt: utc(n.EditedAt),
		Author:  authorBody{Type: n.Author.Type, ID: optional(n.Author.ID), Name: optional(n.Author.Name), Provider: optional(n.Author.Provider)},
		Actions: []NoteAction{},
	}
	admin := p.Role == access.RoleAdmin
	if n.WrittenBy(by) {
		body.Actions = append(body.Actions, NoteEdit)
	}
	if n.WrittenBy(by) || admin {
		body.Actions = append(body.Actions, NoteDelete)
	}
	if admin {
		body.Actions = append(body.Actions, NotePurge)
	}
	return body
}

// noteRequest is the body that adds or edits a note.
type noteRequest struct {
	Body *string `json:"body"`
}

const noteExample = `the body must be JSON such as {"body": "Rebooting db1"}`

// maxNoteBytes bounds the body of a request that adds or edits a note: a
// note of the longest length, in characters of four bytes, with room for
// JSON.
const maxNoteBytes = alert.MaxNoteLength*4 + 1024

// readNote reads the text of a note from a request, or answers why it
// cannot.
func (h *Notes) readNote(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxNoteBytes))
	if err != nil {
		Fail(h.logger, w, r, http.StatusRequestEntityTooLarge, "", "the body is too large")
		return "", false
	}
	var req noteRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		Fail(h.logger, w, r, http.StatusBadRequest, "", noteExample)
		return "", false
	}
	if req.Body == nil {
		Fail(h.logger, w, r, http.StatusBadRequest, "body", "body is required: "+noteExample)
		return "", false
	}
	return *req.Body, true
}

func (h *Notes) list(w http.ResponseWriter, r *http.Request, what string, notes []alert.Note, err error) {
	if errors.Is(err, alert.ErrNotFound) {
		Fail(h.logger, w, r, http.StatusNotFound, "", "no such "+what)
		return
	}
	if err != nil {
		Internal(h.logger, w, r, "read notes", err)
		return
	}
	by, _ := access.FromContext(r.Context())
	body := struct {
		Notes []noteBody `json:"notes"`
	}{Notes: make([]noteBody, 0, len(notes))}
	for _, n := range notes {
		body.Notes = append(body.Notes, noteOf(n, by))
	}
	Write(h.logger, w, r, http.StatusOK, body)
}

func (h *Notes) listOfAlert(w http.ResponseWriter, r *http.Request) {
	notes, err := h.store.AlertNotes(r.Context(), r.PathValue("id"))
	h.list(w, r, "alert", notes, err)
}

func (h *Notes) listOfGroup(w http.ResponseWriter, r *http.Request) {
	notes, err := h.store.GroupNotes(r.Context(), r.PathValue("id"))
	h.list(w, r, "alert group", notes, err)
}

// add returns the handler that adds a note to an alert or, when group is
// set, to a whole group.
func (h *Notes) add(group bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		what, id := "alert", r.PathValue("id")
		if group {
			what = "alert group"
		}
		text, ok := h.readNote(w, r)
		if !ok {
			return
		}
		by, _ := access.FromContext(ctx)
		actor := actorOf(by)
		n := alert.NewNote{AlertID: id, Body: text, Author: actor}
		if group {
			n = alert.NewNote{GroupID: id, Body: text, Author: actor}
		}
		note, err := h.store.AddNote(ctx, n)
		if !h.failed(w, r, what, err) {
			h.logger.InfoContext(ctx, "note added through the API", slog.String("note_id", note.ID), slog.String("group_id", note.GroupID),
				slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
			Write(h.logger, w, r, http.StatusCreated, noteOf(note, by))
		}
	})
}

func (h *Notes) edit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	text, ok := h.readNote(w, r)
	if !ok {
		return
	}
	by, _ := access.FromContext(ctx)
	actor := actorOf(by)
	note, err := h.store.EditNote(ctx, r.PathValue("id"), text, actor)
	if !h.failed(w, r, "note", err) {
		h.logger.InfoContext(ctx, "note edited through the API", slog.String("note_id", note.ID),
			slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
		Write(h.logger, w, r, http.StatusOK, noteOf(note, by))
	}
}

func (h *Notes) remove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.ContentLength > 0 {
		Fail(h.logger, w, r, http.StatusBadRequest, "", "this request takes no body")
		return
	}
	by, _ := access.FromContext(ctx)
	id := r.PathValue("id")
	if !h.failed(w, r, "note", h.store.DeleteNote(ctx, id, actorOf(by), by.Role == access.RoleAdmin)) {
		h.logger.InfoContext(ctx, "note deleted through the API", slog.String("note_id", id),
			slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
		w.WriteHeader(http.StatusNoContent)
	}
}

// purge erases a note and what the timeline kept of it. The route is for
// admins alone; it also takes a note that was deleted.
func (h *Notes) purge(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.ContentLength > 0 {
		Fail(h.logger, w, r, http.StatusBadRequest, "", "this request takes no body")
		return
	}
	by, _ := access.FromContext(ctx)
	id := r.PathValue("id")
	if !h.failed(w, r, "note", h.store.PurgeNote(ctx, id, actorOf(by))) {
		h.logger.InfoContext(ctx, "note purged through the API", slog.String("note_id", id),
			slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
		w.WriteHeader(http.StatusNoContent)
	}
}

// failed answers an error of the store, and reports whether there was one.
func (h *Notes) failed(w http.ResponseWriter, r *http.Request, what string, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, alert.ErrNotFound):
		Fail(h.logger, w, r, http.StatusNotFound, "", "no such "+what)
	case errors.Is(err, alert.ErrNoteBody):
		Fail(h.logger, w, r, http.StatusBadRequest, "body", err.Error())
	case errors.Is(err, alert.ErrNotAuthor):
		Fail(h.logger, w, r, http.StatusForbidden, "", err.Error())
	case errors.Is(err, alert.ErrNoteAuthor):
		Fail(h.logger, w, r, http.StatusForbidden, "", err.Error())
	default:
		Internal(h.logger, w, r, "change note", err)
	}
	return true
}
