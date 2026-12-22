package slack

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
)

// noteCallback is the callback ID of the form in which a note is written.
// Slack sends it back with what was typed.
const noteCallback = "beacon_note"

// The identifiers of the field of the form, under which Slack sends its
// value.
const (
	noteBlock = "note"
	noteInput = "body"
)

// view is a Block Kit modal.
type view struct {
	Type            string `json:"type"`
	CallbackID      string `json:"callback_id"`
	PrivateMetadata string `json:"private_metadata"`
	Title           text   `json:"title"`
	Submit          text   `json:"submit"`
	Close           text   `json:"close"`
	Blocks          []any  `json:"blocks"`
}

// noteView is the form that writes a note on a group. The group is kept in
// the form's private metadata, which Slack sends back with the signed
// submission.
func noteView(groupID string) view {
	return view{
		Type: "modal", CallbackID: noteCallback, PrivateMetadata: groupID,
		Title:  text{Type: "plain_text", Text: "Add a note"},
		Submit: text{Type: "plain_text", Text: "Add note"},
		Close:  text{Type: "plain_text", Text: "Cancel"},
		Blocks: []any{map[string]any{
			"type": "input", "block_id": noteBlock,
			"label": text{Type: "plain_text", Text: "Note"},
			"hint":  text{Type: "plain_text", Text: "Everyone who can see the alert in Beacon and in this message can read it."},
			"element": map[string]any{
				"type": "plain_text_input", "action_id": noteInput, "multiline": true,
				"max_length": alert.MaxNoteLength,
			},
		}},
	}
}

// triggerTimeout bounds the work between a press of "Add note" and the
// form opening, inside the three seconds that Slack accepts its trigger for.
const triggerTimeout = 2500 * time.Millisecond

// OpenView opens a modal for the person who pressed a button, through
// views.open, which needs no scope but the trigger of that press. Slack
// accepts a trigger for three seconds.
func (c *Client) OpenView(ctx context.Context, triggerID string, v view) error {
	_, err := c.call(ctx, "views.open", map[string]any{"trigger_id": triggerID, "view": v})
	return err
}

// openNoteForm answers a press of the button that adds a note: it opens the
// form for a person who is a Beacon user, and tells anybody else why it
// does not. A note is signed by its author, who alone may change it, so it
// is written by a Beacon user and never by a Slack account alone.
func (h *Interactions) openNoteForm(ctx context.Context, integration string, in interaction, groupID string) {
	log := h.logger.With(slog.String("group_id", groupID), slog.String("slack_user", in.User.ID))
	// The trigger is good for three seconds from the press: the form opens
	// within triggerTimeout or not at all. The answers through the response
	// URL, which lasts longer, keep the request's own context.
	form, cancel := context.WithTimeout(ctx, triggerTimeout)
	defer cancel()
	by := h.identify(form, integration, in.User.ID, in.User.Username)
	switch {
	case by.unknown:
		log.WarnContext(ctx, "slack note refused: it could not be checked whether the account is linked to a Beacon user")
		h.respond(ctx, in.ResponseURL, "Beacon could not check who you are just now. Please try again.")
		return
	case !by.linked:
		log.InfoContext(ctx, "slack note refused: the account is not linked to a Beacon user", slog.String("integration", integration))
		h.respond(ctx, in.ResponseURL, h.notLinkedForNotes())
		return
	case !uuidRE.MatchString(groupID):
		h.respond(ctx, in.ResponseURL, "Beacon does not know this alert any more.")
		return
	}
	client := (*h.clients.Load())[integration]
	if client == nil {
		log.ErrorContext(ctx, "slack note: the integration has no client to open the form with", slog.String("integration", integration))
		h.respond(ctx, in.ResponseURL, "Beacon could not open the form just now. Please try again.")
		return
	}
	if err := client.OpenView(form, in.TriggerID, noteView(groupID)); err != nil {
		log.WarnContext(ctx, "open the slack form for a note", slog.Any("error", err))
		h.respond(ctx, in.ResponseURL, "Beacon could not open the form just now. Please try again.")
	}
}

// notLinkedForNotes tells someone whose Slack account belongs to no Beacon
// user why they cannot add a note, and what to do about it.
func (h *Interactions) notLinkedForNotes() string {
	text := "Only Beacon users can add a note, and your Slack account is not connected to one. "
	if url := *h.signInURL.Load(); url != "" {
		return text + "Sign in to Beacon at " + url + " with the same email address as your Slack account, and Beacon connects the two within a minute."
	}
	return text + "Sign in to Beacon with the same email address as your Slack account, and Beacon connects the two within a minute; ask whoever runs Beacon for its address."
}

// submission is the part of a view_submission payload that Beacon reads.
type submission struct {
	View struct {
		CallbackID      string `json:"callback_id"`
		PrivateMetadata string `json:"private_metadata"`
		State           struct {
			Values map[string]map[string]struct {
				Value string `json:"value"`
			} `json:"values"`
		} `json:"state"`
	} `json:"view"`
}

// addNote takes the note that the form was submitted with. The answer goes
// in the HTTP response: an empty one closes the form, and errors keep it
// open with the reason under the field.
func (h *Interactions) addNote(ctx context.Context, w http.ResponseWriter, integration string, in interaction, raw []byte) {
	var sub submission
	if json.Unmarshal(raw, &sub) != nil || sub.View.CallbackID != noteCallback {
		// A form Beacon did not open: close it.
		return
	}
	groupID := sub.View.PrivateMetadata
	log := h.logger.With(slog.String("group_id", groupID), slog.String("slack_user", in.User.ID))
	by := h.identify(ctx, integration, in.User.ID, in.User.Username)
	if by.unknown {
		formError(w, "Beacon could not check who you are just now. Please try again.")
		return
	}
	if !by.linked {
		// The account was linked when the form opened; it is not now.
		formError(w, h.notLinkedForNotes())
		return
	}
	err := alert.ErrNotFound
	if uuidRE.MatchString(groupID) {
		body := sub.View.State.Values[noteBlock][noteInput].Value
		_, err = h.alerts.AddNote(ctx, alert.NewNote{GroupID: groupID, Body: body, Author: by.actor})
	}
	switch {
	case err == nil:
		// The message shows the note once the pipeline updates it.
		log.InfoContext(ctx, "note added from slack", slog.String("by_user", by.actor.ID))
	case errors.Is(err, alert.ErrNoteBody):
		formError(w, "A note is 1 to 2000 characters.")
	case errors.Is(err, alert.ErrNotFound):
		formError(w, "Beacon does not know this alert any more.")
	default:
		log.ErrorContext(ctx, "add a note from slack", slog.Any("error", err))
		formError(w, "Beacon could not add the note just now. Please try again.")
	}
}

// formError keeps the form open and shows text under its field.
func formError(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"response_action": "errors", "errors": map[string]string{noteBlock: text}})
}
