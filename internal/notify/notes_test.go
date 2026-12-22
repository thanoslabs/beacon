package notify_test

import (
	"context"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/notify"
)

// editor is a channel that edits its messages in place.
type editor struct{ notify.Channel }

func (editor) EditsInPlace() bool { return true }

// TestNotesUpdateTheMessages: a note on a group that people were told about
// is told at once to a channel that edits in place, so the message shows it;
// and a deleted note is told too, so the message stops showing it. A note on
// a group nobody was told about queues nothing: the first message shows it.
func TestNotesUpdateTheMessages(t *testing.T) {
	f := newGroupFixture(t)
	f.p.Register(f.integrationID, editor{undelivered})
	ctx := context.Background()
	author := alert.User("6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0a01", "Grace")

	a := f.join("db1")
	if _, err := f.alerts.AddNote(ctx, alert.NewNote{AlertID: a.ID, Body: "before anyone was told", Author: author}); err != nil {
		t.Fatal(err)
	}
	f.expect("a note before the first message", a.GroupID, "")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("the first message", a.GroupID, "escalation_step")
	f.sent()

	n, err := f.alerts.AddNote(ctx, alert.NewNote{GroupID: a.GroupID, Body: "rack 4 lost power", Author: author})
	if err != nil {
		t.Fatal(err)
	}
	f.expect("a note", a.GroupID, "escalation_step,group_update")
	if _, err := f.alerts.EditNote(ctx, n.ID, "rack 4 is back", author); err != nil {
		t.Fatal(err)
	}
	f.expect("an edit while the update waits", a.GroupID, "escalation_step,group_update")
	f.sent()
	if err := f.alerts.DeleteNote(ctx, n.ID, author, false); err != nil {
		t.Fatal(err)
	}
	f.expect("a deleted note", a.GroupID, "escalation_step,group_update,group_update")
}

// TestNotesSendNoNewMessages: a channel that delivers a new message for
// every update (email, a webhook) is not told about a note, and neither is a
// person paged directly: they see the notes in their next update.
func TestNotesSendNoNewMessages(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	author := alert.User("6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0a01", "Grace")
	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.sent()

	if _, err := f.alerts.AddNote(ctx, alert.NewNote{GroupID: a.GroupID, Body: "rack 4 lost power", Author: author}); err != nil {
		t.Fatal(err)
	}
	f.expect("a note to a channel that does not edit", a.GroupID, "escalation_step")

	f.p.Register(f.integrationID, editor{undelivered})
	var userID string
	if err := f.pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ('grace@example.com') RETURNING id::text`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE notifications SET user_id = $2 WHERE alert_group_id = $1`, a.GroupID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.alerts.AddNote(ctx, alert.NewNote{GroupID: a.GroupID, Body: "rack 4 is back", Author: author}); err != nil {
		t.Fatal(err)
	}
	f.expect("a note to a person", a.GroupID, "escalation_step")

	// What changes state is still told to all of them.
	if _, err := f.alerts.Apply(ctx, a.ID, alert.ActionAcknowledge, alert.User(userID, "Grace"), alert.Options{}); err != nil {
		t.Fatal(err)
	}
	f.expect("an acknowledgement", a.GroupID, "escalation_step,group_update")
}

// TestMessageCarriesTheNotes: what a channel is given holds the notes that
// have not been deleted, oldest first.
func TestMessageCarriesTheNotes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	a := f.fire("DiskFull")
	author := alert.APIToken("6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0a03", "deploy")
	for _, body := range []string{"first", "gone", "second"} {
		n, err := f.alerts.AddNote(ctx, alert.NewNote{AlertID: a.ID, Body: body, Author: author})
		if err != nil {
			t.Fatal(err)
		}
		if body == "gone" {
			if err := f.alerts.DeleteNote(ctx, n.ID, author, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := make(chan notify.Message, 1)
	p := f.pipeline(fastConfig(), channelFunc(func(_ context.Context, m notify.Message) (string, error) {
		got <- m
		return "ref-1", nil
	}))
	f.enqueue(p, a.GroupID, notify.ReasonEscalationStep)
	f.run(p)
	m := <-got
	if len(m.Notes) != 2 || m.Notes[0].Body != "first" || m.Notes[1].Body != "second" || m.Notes[0].Author.Name != "deploy" {
		t.Errorf("notes = %+v, want the two that are left, oldest first", m.Notes)
	}
}
