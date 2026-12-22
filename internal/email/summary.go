package email

import (
	"strings"

	"github.com/thanoslabs/beacon/internal/notify"
)

// describeSummary works out what the email of a summary says.
func describeSummary(s notify.Summary) content {
	c := content{
		state: "SUMMARY", summary: true, title: s.Title(), description: s.Period() + "\n" + s.Counts(),
		reason: "the configuration asks for a summary of alerts",
	}
	for _, a := range s.Overview.Oldest {
		line := clip(oneLine(notify.AlertTitle(a)), maxSummary)
		if labels := labelPairs(a.Labels); len(labels) > 0 {
			line += " (" + clip(strings.Join(labels, ", "), maxLabel) + ")"
		}
		line += ": " + s.Notes(a)
		if note := s.LatestNote(a); note != "" {
			line += ". Latest note: " + clip(note, maxSummary)
		}
		c.listed = append(c.listed, line)
	}
	if more := s.More(); more != "" {
		c.listed = append(c.listed, more)
	}
	if len(c.listed) > 0 {
		c.count = "Still firing, oldest first:"
	}
	if u := webAddress(s.URL); u != "" {
		c.links = []link{{"Open in Beacon", u}}
	}
	return c
}
