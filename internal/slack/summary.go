package slack

import (
	"strings"

	"github.com/thanoslabs/beacon/internal/notify"
)

// How much of each alert a summary shows, and how many alerts go into one
// section. Eight lines of 100 bytes of title, 80 of labels, what
// Summary.Notes says and 60 of the latest note stay within the 3000
// characters of a section.
const (
	maxSummaryTitle   = 100
	maxSummaryLabels  = 80
	maxSummaryNote    = 60
	summaryPerSection = 8
)

// renderSummary builds the message of a summary. It has no buttons: it is
// about many groups.
func renderSummary(s notify.Summary) message {
	title := ":bar_chart: *" + escape(s.Title()) + "*"
	blocks := []block{{Type: "section", Text: mrkdwn(title + "\n" + escape(s.Period()) + "\n" + s.Counts())}}
	var lines []string
	flush := func() {
		if len(lines) > 0 {
			blocks = append(blocks, block{Type: "section", Text: mrkdwn(strings.Join(lines, "\n"))})
		}
		lines = nil
	}
	for i, a := range s.Overview.Oldest {
		if i == 0 {
			lines = append(lines, "*Still firing, oldest first*")
		} else if i%summaryPerSection == 0 {
			flush()
		}
		line := appearance[a.Status].emoji + " " + clip(escape(oneLine(notify.AlertTitle(a))), maxSummaryTitle)
		if labels := oneLine(labelLine(a.Labels, maxSummaryLabels)); labels != "" {
			line += " " + labels
		}
		line += " · " + s.Notes(a)
		if note := s.LatestNote(a); note != "" {
			line += " · :memo: " + clip(escape(note), maxSummaryNote)
		}
		lines = append(lines, line)
	}
	if more := s.More(); more != "" {
		lines = append(lines, more)
	}
	flush()
	if u := link(s.URL, "Open in Beacon", maxLinkURL); u != "" {
		blocks = append(blocks, block{Type: "context", Elements: []any{mrkdwn(u)}})
	}
	return message{Text: escape(s.Title()) + ": " + s.Counts(), Blocks: blocks}
}

// oneLine makes every run of white space one space. An alert in a summary is
// one line, and its text must not look like the line of another.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
