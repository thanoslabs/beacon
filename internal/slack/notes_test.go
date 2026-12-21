package slack_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

func TestNoteFromSlack(t *testing.T) {
	f := newActionsFixture(t)
	a, msg := f.posted(t)

	// Every message offers to add a note.
	if code := f.fake.Click(t, f.url, signingSecret, msg, "beacon_note", alice); code != http.StatusOK {
		t.Fatalf("click = %d, want 200", code)
	}
	views := f.fake.Views()
	if len(views) != 1 {
		t.Fatalf("%d views opened, want the form", len(views))
	}
	if views[0].View["private_metadata"] != a.GroupID {
		t.Errorf("the form is for %v, want the group %s", views[0].View["private_metadata"], a.GroupID)
	}

	// An empty note keeps the form open with the reason.
	code, answer := f.fake.Submit(t, f.url, signingSecret, views[0], alice, "   ")
	if code != http.StatusOK || answer["response_action"] != "errors" {
		t.Fatalf("empty note = %d %v, want the form kept open with an error", code, answer)
	}

	hostile := "<!channel> rebooting *db1* <https://evil.example|docs> & waiting"
	code, answer = f.fake.Submit(t, f.url, signingSecret, views[0], alice, hostile)
	if code != http.StatusOK || answer != nil {
		t.Fatalf("note = %d %v, want 200 with an empty body, which closes the form", code, answer)
	}
	notes, err := f.alerts.GroupNotes(context.Background(), a.GroupID)
	if err != nil || len(notes) != 1 {
		t.Fatalf("GroupNotes = %v, %v; want the note", notes, err)
	}
	want := alert.Actor{Type: alert.ActorUser, ID: f.aliceID, Provider: "slack", Name: "alice"}
	if n := notes[0]; n.Body != hostile || n.AlertID != "" || n.Author != want {
		t.Errorf("note = %+v, want the text on the group by Alice's user", n)
	}

	// The message shows the note, escaped.
	f.attempts(t)
	msgs := f.fake.Messages()
	if len(msgs) != 1 || msgs[0].Updates != 1 {
		t.Fatalf("%d messages, want the one message updated", len(msgs))
	}
	body := msgs[0].JSON()
	if !strings.Contains(body, "Notes") || !strings.Contains(body, "*alice*") ||
		!strings.Contains(body, `\u0026lt;!channel\u0026gt; rebooting *db1* \u0026lt;https://evil.example|docs\u0026gt; \u0026amp; waiting`) {
		t.Errorf("message: %s", body)
	}
	if strings.Contains(body, "<!channel>") || strings.Contains(body, "<https://evil") {
		t.Errorf("the note's markup reached the message: %s", body)
	}
}

func TestNoteFromSlackNeedsABeaconUser(t *testing.T) {
	f := newActionsFixture(t)
	a, msg := f.posted(t)
	if code := f.fake.Click(t, f.url, signingSecret, msg, "beacon_note", carol); code != http.StatusOK {
		t.Fatalf("click = %d, want 200", code)
	}
	if n := len(f.fake.Views()); n != 0 {
		t.Errorf("%d views opened for an account that is nobody in Beacon", n)
	}
	responses := f.fake.Responses()
	if len(responses) != 1 || !strings.Contains(responses[0]["text"].(string), "Only Beacon users can add a note") {
		t.Errorf("responses = %v, want the reason", responses)
	}

	// A form submitted by somebody who is not linked adds nothing, even
	// one that a linked person opened.
	if code := f.fake.Click(t, f.url, signingSecret, msg, "beacon_note", alice); code != http.StatusOK {
		t.Fatalf("click = %d", code)
	}
	code, answer := f.fake.Submit(t, f.url, signingSecret, f.fake.Views()[0], carol, "mine")
	if code != http.StatusOK || answer["response_action"] != "errors" {
		t.Errorf("submit by Carol = %d %v, want the form kept open with an error", code, answer)
	}
	if notes, _ := f.alerts.GroupNotes(context.Background(), a.GroupID); len(notes) != 0 {
		t.Errorf("notes = %v, want none", notes)
	}

	// A form whose group is unknown adds nothing either.
	forged := f.fake.Views()[0]
	forged.View = map[string]any{}
	for k, v := range f.fake.Views()[0].View {
		forged.View[k] = v
	}
	forged.View["private_metadata"] = "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0aff"
	if _, answer := f.fake.Submit(t, f.url, signingSecret, forged, alice, "x"); answer["response_action"] != "errors" {
		t.Errorf("note on an unknown group = %v, want an error", answer)
	}
	_ = slacktest.User{}
}
