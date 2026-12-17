package calendar

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var moment = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// unfold undoes the folding and returns the content lines. It fails the test
// when a line is not as RFC 5545 wants it.
func unfold(t *testing.T, raw []byte) []string {
	t.Helper()
	body, ok := strings.CutSuffix(string(raw), "\r\n")
	if !ok {
		t.Fatalf("the calendar does not end with CRLF: %q", raw)
	}
	var out []string
	for _, l := range strings.Split(body, "\r\n") {
		if len(l) > maxLine || strings.ContainsAny(l, "\r\n") || !utf8.ValidString(l) {
			t.Errorf("the line %q is too long, holds a line break or splits a character", l)
		}
		if rest, more := strings.CutPrefix(l, " "); more {
			out[len(out)-1] += rest
			continue
		}
		out = append(out, l)
	}
	return out
}

func TestRender(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	got := unfold(t, render("On call: primary", []event{{
		uid: "x-20260302@beacon", start: time.Date(2026, 3, 2, 9, 0, 0, 0, berlin), end: time.Date(2026, 3, 9, 9, 0, 0, 0, berlin),
		summary: "Grace Hopper on call: primary", url: "https://beacon.example.com/schedules/primary",
	}}, moment))
	want := []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Beacon//On-call calendar feed//EN", "CALSCALE:GREGORIAN",
		"NAME:On call: primary", "X-WR-CALNAME:On call: primary", "REFRESH-INTERVAL;VALUE=DURATION:PT1H", "X-PUBLISHED-TTL:PT1H",
		"BEGIN:VEVENT", "UID:x-20260302@beacon", "DTSTAMP:20260301T120000Z", "DTSTART:20260302T080000Z", "DTEND:20260309T080000Z",
		"SUMMARY:Grace Hopper on call: primary", "URL:https://beacon.example.com/schedules/primary", "TRANSP:TRANSPARENT", "END:VEVENT",
		"END:VCALENDAR",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calendar:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestRenderWithoutEvents has a component all the same: a calendar without
// one is not valid, and some refuse to subscribe to it.
func TestRenderWithoutEvents(t *testing.T) {
	got := strings.Join(unfold(t, render("On call: Ada", nil, moment)), "\n")
	if strings.Contains(got, "VEVENT") || !strings.Contains(got, "BEGIN:VTIMEZONE") {
		t.Errorf("calendar without events:\n%s", got)
	}
}

// TestANameCannotAddToTheCalendar gives a person a name that tries to end
// the event and start another, and one that is long and not ASCII.
func TestANameCannotAddToTheCalendar(t *testing.T) {
	long := strings.Repeat("Žofie 电话 ", 30)
	got := unfold(t, render("On call", []event{
		{uid: "1", start: moment, end: moment, summary: "Eve\r\nEND:VEVENT\nBEGIN:VEVENT\rX:\x00y, a; b\\ \xff"},
		{uid: "2", start: moment, end: moment, summary: long},
	}, moment))
	events := 0
	for _, l := range got {
		if l == "BEGIN:VEVENT" {
			events++
		}
	}
	joined := strings.Join(got, "\n")
	if events != 2 || !strings.Contains(joined, `SUMMARY:Eve\nEND:VEVENT\nBEGIN:VEVENTX:y\, a\; b\\ `+"�") || !strings.Contains(joined, "SUMMARY:"+long) {
		t.Errorf("%d events:\n%s", events, joined)
	}
}
