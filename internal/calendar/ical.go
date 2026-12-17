package calendar

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// event is one entry of a calendar.
type event struct {
	uid         string
	start, end  time.Time
	summary     string
	description string
	// url is a page about the event, or empty.
	url string
}

// utc is how iCalendar writes a moment in UTC. Every time of a feed is
// written so: the reader's calendar shows it in the reader's zone, and no
// definition of a time zone has to travel with the feed.
const utc = "20060102T150405Z"

// refresh is how often a feed suggests to be read again. A calendar may
// follow it or not.
const refresh = "PT1H"

// emptyZone stands in a calendar without events, which RFC 5545 does not
// allow: a calendar has at least one component. Nothing refers to it.
var emptyZone = []string{
	"BEGIN:VTIMEZONE", "TZID:UTC", "BEGIN:STANDARD", "DTSTART:19700101T000000", "TZOFFSETFROM:+0000", "TZOFFSETTO:+0000", "END:STANDARD", "END:VTIMEZONE",
}

// render writes a calendar in the form of RFC 5545.
func render(name string, events []event, now time.Time) []byte {
	var b strings.Builder
	line := func(s string) { fold(&b, s) }
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//Beacon//On-call calendar feed//EN")
	line("CALSCALE:GREGORIAN")
	// The name is written twice: NAME is the standard (RFC 7986), and the
	// other is what the calendars in use read.
	line("NAME:" + text(name))
	line("X-WR-CALNAME:" + text(name))
	line("REFRESH-INTERVAL;VALUE=DURATION:" + refresh)
	line("X-PUBLISHED-TTL:" + refresh)
	for _, e := range events {
		line("BEGIN:VEVENT")
		line("UID:" + text(e.uid))
		line("DTSTAMP:" + now.UTC().Format(utc))
		line("DTSTART:" + e.start.UTC().Format(utc))
		line("DTEND:" + e.end.UTC().Format(utc))
		line("SUMMARY:" + text(e.summary))
		if e.description != "" {
			line("DESCRIPTION:" + text(e.description))
		}
		if e.url != "" {
			line("URL:" + e.url)
		}
		// Being on call does not make someone busy.
		line("TRANSP:TRANSPARENT")
		line("END:VEVENT")
	}
	if len(events) == 0 {
		for _, l := range emptyZone {
			line(l)
		}
	}
	line("END:VCALENDAR")
	return []byte(b.String())
}

var escaper = strings.NewReplacer(`\`, `\\`, `;`, `\;`, `,`, `\,`, "\n", `\n`)

// text writes a value of the type TEXT. What people are called comes from
// the identity provider, so nothing in it may end the line or start a
// property.
func text(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\r\n", "\n"), "�")
	return escaper.Replace(strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
}

// maxLine is how many octets a line may have, without its end.
const maxLine = 75

// fold writes a content line, in as many lines as it takes: each that
// continues another begins with a space. A character is never split.
func fold(b *strings.Builder, s string) {
	limit := maxLine
	for len(s) > limit {
		cut := limit
		for !utf8.RuneStart(s[cut]) {
			cut--
		}
		b.WriteString(s[:cut])
		b.WriteString("\r\n ")
		s = s[cut:]
		limit = maxLine - 1
	}
	b.WriteString(s)
	b.WriteString("\r\n")
}
