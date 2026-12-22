package alert_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/alert"
)

const (
	grace = "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0a01"
	alan  = "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0a02"
	token = "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0a03"
)

func TestNotes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	fire := func(fingerprint string) alert.Alert {
		firing := f.firing(fingerprint)
		firing.Group = alert.Grouping{Key: "rack", Interval: time.Minute}
		a, _, err := f.store.Fire(ctx, firing)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a, b := fire("fp1"), fire("fp2")
	if a.GroupID != b.GroupID {
		t.Fatal("the alerts are in different groups")
	}
	var told []alert.EventType
	f.store.Observe(func(_ context.Context, _ pgx.Tx, ev alert.Event, obs alert.Alert) error {
		if obs.GroupID != ev.GroupID {
			t.Errorf("observer told about group %q for an event of group %q", obs.GroupID, ev.GroupID)
		}
		told = append(told, ev.Type)
		return nil
	})

	onAlert, err := f.store.AddNote(ctx, alert.NewNote{AlertID: a.ID, Body: "  rebooting db1\n", Author: alert.User(grace, "Grace Hopper")})
	if err != nil {
		t.Fatalf("AddNote on the alert: %v", err)
	}
	if onAlert.Body != "rebooting db1" || onAlert.AlertID != a.ID || onAlert.GroupID != a.GroupID || onAlert.Author.Name != "Grace Hopper" {
		t.Errorf("note = %+v", onAlert)
	}
	if !onAlert.CreatedAt.Equal(f.clock.Now()) || onAlert.EditedAt != nil {
		t.Errorf("times = %v, %v; want the clock's, and no edit", onAlert.CreatedAt, onAlert.EditedAt)
	}
	f.clock.Advance(time.Minute)
	onGroup, err := f.store.AddNote(ctx, alert.NewNote{GroupID: a.GroupID, Body: "the whole rack", Author: alert.APIToken(token, "deploy")})
	if err != nil {
		t.Fatalf("AddNote on the group: %v", err)
	}
	f.clock.Advance(time.Minute)
	if _, err := f.store.AddNote(ctx, alert.NewNote{AlertID: b.ID, Body: "db2 too", Author: alert.User(alan, "Alan")}); err != nil {
		t.Fatalf("AddNote on the other alert: %v", err)
	}

	// An alert's notes are its own and its group's; the group's are all.
	notes, err := f.store.AlertNotes(ctx, a.ID)
	if err != nil || len(notes) != 2 || notes[0].ID != onAlert.ID || notes[1].ID != onGroup.ID {
		t.Fatalf("AlertNotes = %+v, %v; want the alert's note and the group's", notes, err)
	}
	if notes, err := f.store.GroupNotes(ctx, a.GroupID); err != nil || len(notes) != 3 {
		t.Fatalf("GroupNotes = %d notes, %v; want 3", len(notes), err)
	}

	// Only the author may change a note, from wherever they act.
	if _, err := f.store.EditNote(ctx, onAlert.ID, "not mine", alert.User(alan, "Alan")); !errors.Is(err, alert.ErrNotAuthor) {
		t.Errorf("EditNote by another user = %v, want ErrNotAuthor", err)
	}
	if err := f.store.DeleteNote(ctx, onGroup.ID, alert.User(token, "a user with the token's ID"), false); !errors.Is(err, alert.ErrNotAuthor) {
		t.Errorf("DeleteNote by a user with the token's identifier = %v, want ErrNotAuthor", err)
	}
	f.clock.Advance(time.Minute)
	edited, err := f.store.EditNote(ctx, onAlert.ID, "rebooted db1, watching", alert.LinkedChatUser(grace, "slack", "U1", "grace"))
	if err != nil {
		t.Fatalf("EditNote by the author from Slack: %v", err)
	}
	if edited.Body != "rebooted db1, watching" || edited.EditedAt == nil || !edited.EditedAt.Equal(f.clock.Now()) || !edited.CreatedAt.Equal(onAlert.CreatedAt) {
		t.Errorf("edited = %+v", edited)
	}
	if err := f.store.DeleteNote(ctx, onGroup.ID, alert.APIToken(token, "deploy"), false); err != nil {
		t.Fatalf("DeleteNote by the author: %v", err)
	}
	if _, err := f.store.Note(ctx, onGroup.ID); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("Note of a deleted note = %v, want ErrNotFound", err)
	}
	if _, err := f.store.EditNote(ctx, onGroup.ID, "again", alert.APIToken(token, "deploy")); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("EditNote of a deleted note = %v, want ErrNotFound", err)
	}
	if err := f.store.DeleteNote(ctx, onGroup.ID, alert.APIToken(token, "deploy"), true); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("DeleteNote twice = %v, want ErrNotFound", err)
	}

	// The deleted note leaves the alert; the timeline keeps what each
	// change replaced, and who made it.
	var body string
	if err := f.pool.QueryRow(ctx, `SELECT body FROM alert_notes WHERE id = $1`, onGroup.ID).Scan(&body); err != nil || body != "" {
		t.Errorf("stored body of a deleted note = %q, %v; want it empty", body, err)
	}
	events := f.timeline(t, a.ID)
	if got, want := eventTypes(events), []alert.EventType{alert.EventFired, alert.EventNoteAdded, alert.EventNoteAdded, alert.EventNoteEdited, alert.EventNoteDeleted}; !reflect.DeepEqual(got, want) {
		t.Fatalf("timeline = %v, want %v", got, want)
	}
	if ed := events[3]; ed.Data["note_id"] != onAlert.ID || ed.Data["was"] != "rebooting db1" {
		t.Errorf("edited event data = %v; want the note and the text it replaced", ed.Data)
	}
	if del := events[4]; del.AlertID != "" || del.Data["note_id"] != onGroup.ID || del.Data["was"] != "the whole rack" || del.Actor.Type != alert.ActorAPIToken {
		t.Errorf("deleted event = %+v; want the group's note and its text, by the token", del)
	}

	// Anybody may delete when the caller allows it, as for an admin.
	f.clock.Advance(time.Minute)
	if err := f.store.DeleteNote(ctx, onAlert.ID, alert.User(alan, "Alan"), true); err != nil {
		t.Fatalf("DeleteNote by an admin who is not the author: %v", err)
	}

	// A purge blanks the note and every text of it that the timeline kept,
	// whether the note was deleted or not, and says who purged it.
	if err := f.store.PurgeNote(ctx, onAlert.ID, alert.User(alan, "Alan")); err != nil {
		t.Fatalf("PurgeNote of a deleted note: %v", err)
	}
	if err := f.store.PurgeNote(ctx, onAlert.ID, alert.User(alan, "Alan")); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("PurgeNote twice = %v, want ErrNotFound", err)
	}
	if err := f.store.PurgeNote(ctx, "not-a-uuid", alert.User(alan, "Alan")); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("PurgeNote of a malformed identifier = %v, want ErrNotFound", err)
	}
	events = f.timeline(t, a.ID)
	if got, want := eventTypes(events), []alert.EventType{alert.EventFired, alert.EventNoteAdded, alert.EventNoteAdded, alert.EventNoteEdited, alert.EventNoteDeleted, alert.EventNoteDeleted, alert.EventNotePurged}; !reflect.DeepEqual(got, want) {
		t.Fatalf("timeline = %v, want %v", got, want)
	}
	for _, ev := range events[1:] {
		for k, v := range ev.Data {
			if s, ok := v.(string); ok && strings.Contains(s, "db1") {
				t.Errorf("event %s data %s = %q holds the text of the purged note", ev.Type, k, s)
			}
		}
	}
	if ed := events[3]; ed.Data["purged"] != true {
		t.Errorf("edited event of the purged note = %v; want it marked purged", ed.Data)
	}
	if del := events[4]; del.Data["was"] != "the whole rack" {
		t.Errorf("deleted event of another note = %v; a purge must leave it", del.Data)
	}
	if p := events[6]; p.Data["note_id"] != onAlert.ID || p.Actor.ID != alan {
		t.Errorf("purged event = %+v; want the note, by Alan", p)
	}
	if got, want := told, []alert.EventType{alert.EventNoteAdded, alert.EventNoteAdded, alert.EventNoteAdded, alert.EventNoteEdited, alert.EventNoteDeleted, alert.EventNoteDeleted, alert.EventNotePurged}; !reflect.DeepEqual(got, want) {
		t.Errorf("observers told %v, want %v", got, want)
	}

	latest, err := alert.LatestNotes(ctx, f.pool, []string{a.ID, b.ID})
	if _, ok := latest[a.ID]; err != nil || ok || latest[b.ID].Body != "db2 too" {
		t.Errorf("LatestNotes = %+v, %v; want nothing for the alert whose notes were deleted", latest, err)
	}
}

func TestNoteIsChecked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	a := f.fire(t, "fp1")
	by := alert.User(grace, "Grace")
	for name, n := range map[string]alert.NewNote{
		"empty":        {AlertID: a.ID, Body: " \n\t", Author: by},
		"too long":     {AlertID: a.ID, Body: strings.Repeat("é", alert.MaxNoteLength+1), Author: by},
		"not UTF-8":    {AlertID: a.ID, Body: "\xff", Author: by},
		"source":       {AlertID: a.ID, Body: "x", Author: alert.Source(f.sourceID)},
		"chat account": {AlertID: a.ID, Body: "x", Author: alert.ChatUser("slack", "U1", "someone")},
	} {
		if _, err := f.store.AddNote(ctx, n); err == nil {
			t.Errorf("%s: AddNote succeeded", name)
		}
	}
	if _, err := f.store.AddNote(ctx, alert.NewNote{AlertID: a.ID, Body: strings.Repeat("é", alert.MaxNoteLength), Author: by}); err != nil {
		t.Errorf("AddNote of the longest note: %v", err)
	}
	for name, n := range map[string]alert.NewNote{
		"no alert":    {AlertID: "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0aff", Body: "x", Author: by},
		"not an ID":   {AlertID: "nope", Body: "x", Author: by},
		"no group":    {GroupID: "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0aff", Body: "x", Author: by},
		"group words": {GroupID: "nope", Body: "x", Author: by},
	} {
		if _, err := f.store.AddNote(ctx, n); !errors.Is(err, alert.ErrNotFound) {
			t.Errorf("%s: AddNote = %v, want ErrNotFound", name, err)
		}
	}
	if _, err := f.store.EditNote(ctx, "nope", "x", by); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("EditNote of no note = %v, want ErrNotFound", err)
	}
	if _, err := f.store.AlertNotes(ctx, "nope"); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("AlertNotes of no alert = %v", err)
	}
	if _, err := f.store.GroupNotes(ctx, "6f9b6f4e-8a51-4c43-9d77-3f1c8d1f0aff"); !errors.Is(err, alert.ErrNotFound) {
		t.Errorf("GroupNotes of no group = %v", err)
	}
}
