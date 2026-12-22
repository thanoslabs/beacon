package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

// TestNoteFromSlack: a person whose Slack account is linked presses "Add
// note" on the message, writes in the form Slack opens, and the message
// shows the note under their Beacon name.
func TestNoteFromSlack(t *testing.T) {
	b, ada, name := startSignedIn(t)
	if code, res := b.webhook(diskFull); code != http.StatusCreated {
		t.Fatalf("webhook = %d %v", code, res)
	}
	msg := b.message("the alert in Slack", contains("*Firing*", "beacon_note"))
	if code := b.click(msg, "beacon_note", ada); code != http.StatusOK {
		t.Fatalf("click = %d", code)
	}
	var views []slacktest.View
	b.waitFor("the form", func() bool { views = b.slack.Views(); return len(views) == 1 })
	code, answer := b.slack.Submit(t, b.url+"/api/v1/integrations/slack/interactions", signingSecret, views[0], ada, "Rebooting db1 <!channel>")
	if code != http.StatusOK || answer != nil {
		t.Fatalf("submit = %d %v, want the form closed", code, answer)
	}
	b.message("the note in Slack", contains("Notes", "*"+name+"*", `Rebooting db1 \u0026lt;!channel\u0026gt;`))
}

// TestNotesAPI: a note added through the API reaches the Slack message;
// only its author edits or deletes it, and a deleted note leaves the
// message and its text leaves Beacon.
func TestNotesAPI(t *testing.T) {
	b, admin, bare, memberToken := signedIn(t)
	code, res := b.webhook(diskFull)
	if code != http.StatusCreated {
		t.Fatalf("webhook = %d %v", code, res)
	}
	alertID := res["alert_id"]
	b.message("the alert in Slack", contains("*Firing*"))

	if code, body := b.api(bare, "POST", "/api/v1/alerts/"+alertID+"/notes", "", `{"body": "x"}`); code != http.StatusUnauthorized {
		t.Errorf("a note without a credential = %d %v, want 401", code, body)
	}
	code, note := b.api(bare, "POST", "/api/v1/alerts/"+alertID+"/notes", memberToken, `{"body": "Cleared old WAL files"}`)
	if code != http.StatusCreated || note["body"] != "Cleared old WAL files" {
		t.Fatalf("add a note = %d %v", code, note)
	}
	noteID := note["id"].(string)
	b.message("the note in Slack", contains("Notes", "*responder*", "Cleared old WAL files"))

	if code, body := b.api(admin, "PATCH", "/api/v1/notes/"+noteID, "", `{"body": "not mine"}`); code != http.StatusForbidden {
		t.Errorf("an admin edits somebody else's note = %d %v, want 403", code, body)
	}
	if code, body := b.api(bare, "PATCH", "/api/v1/notes/"+noteID, memberToken, `{"body": "Cleared old WAL files, 40% free"}`); code != http.StatusOK || body["edited_at"] == nil {
		t.Fatalf("edit = %d %v", code, body)
	}
	b.message("the edited note in Slack", contains("(edited): Cleared old WAL files, 40% free"))
	if code, body := b.api(bare, "DELETE", "/api/v1/notes/"+noteID, memberToken, ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d %v", code, body)
	}
	b.message("the message without the note", func(m slacktest.Message) bool { return !strings.Contains(m.JSON(), "WAL") })
	events := strings.Join(b.timeline(alertID, 6), ",")
	for _, want := range []string{"note_added by api_token", "note_edited by api_token", "note_deleted by api_token"} {
		if !strings.Contains(events, want) {
			t.Errorf("timeline = %v, want %s", events, want)
		}
	}
	var stored string
	if err := b.db.QueryRow(t.Context(), `SELECT body FROM alert_notes WHERE id = $1`, noteID).Scan(&stored); err != nil || stored != "" {
		t.Errorf("stored text of the deleted note = %q, %v; want none", stored, err)
	}
}
