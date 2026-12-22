package discord

import (
	"strings"

	"github.com/thanoslabs/beacon/internal/notify"
)

// How much of each alert a summary shows. Twenty lines of 60 bytes of title,
// 40 of labels, what Summary.Notes says and 30 of the latest note stay
// within the 4096 characters of an embed. The
// link comes on top of that and can be long, so it is left out when it does
// not fit.
const (
	maxEmbedText     = 4096
	maxSummaryTitle  = 60
	maxSummaryNote   = 30
	maxSummaryLabels = 40
	summaryColor     = 0x2E90FA
)

// renderSummary builds the message of a summary. It has no buttons: it is
// about many groups.
func renderSummary(s notify.Summary) message {
	lines := []string{s.Counts()}
	for i, a := range s.Overview.Oldest {
		if i == 0 {
			lines = append(lines, "", "**Still firing, oldest first**")
		}
		line := appearance[a.Status].emoji + " " + clip(escape(oneLine(notify.AlertTitle(a))), maxSummaryTitle)
		if labels := labelLine(a.Labels, maxSummaryLabels); labels != "" {
			line += " " + labels
		}
		line += " · " + s.Notes(a)
		if note := s.LatestNote(a); note != "" {
			line += " · 📝 " + clip(escape(note), maxSummaryNote)
		}
		lines = append(lines, line)
	}
	if more := s.More(); more != "" {
		lines = append(lines, more)
	}
	text := strings.Join(lines, "\n")
	if u := link(s.URL, "Open in Beacon"); u != "" && len(text)+len("\n\n")+len(u) <= maxEmbedText {
		text += "\n\n" + u
	}
	return message{
		Content:         "📊 **" + escape(s.Title()) + "**\n" + escape(s.Period()),
		Embeds:          []embed{{Description: text, Color: summaryColor}},
		Components:      []actionRow{},
		AllowedMentions: allowedMentions{Parse: []string{}},
	}
}
