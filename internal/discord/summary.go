package discord

import (
	"strings"

	"github.com/thanoslabs/beacon/internal/notify"
)

// How much of each alert a summary shows. Twenty lines of 80 bytes of title,
// 50 of labels and the notes stay within the 4096 characters of an embed.
const (
	maxSummaryTitle  = 80
	maxSummaryLabels = 50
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
		lines = append(lines, line+" · "+s.Notes(a))
	}
	if more := s.More(); more != "" {
		lines = append(lines, more)
	}
	if u := link(s.URL, "Open in Beacon"); u != "" {
		lines = append(lines, "", u)
	}
	return message{
		Content:         "📊 **" + escape(s.Title()) + "**\n" + escape(s.Period()),
		Embeds:          []embed{{Description: strings.Join(lines, "\n"), Color: summaryColor}},
		Components:      []actionRow{},
		AllowedMentions: allowedMentions{Parse: []string{}},
	}
}
