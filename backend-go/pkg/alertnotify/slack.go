package alertnotify

import (
	"fmt"
	"strings"

	"air-traffic-control/backend/pkg/alertsapi"
)

// Slack Block Kit limits (https://api.slack.com/reference/block-kit).
const (
	// slackMaxBlocks caps the blocks of one Slack message.
	slackMaxBlocks = 50
	// slackMaxHeaderRunes caps a header block's text.
	slackMaxHeaderRunes = 150
	// slackMaxSectionRunes caps a section block's text.
	slackMaxSectionRunes = 3000
)

// Slack text object types.
const (
	slackPlainText = "plain_text"
	slackMrkdwn    = "mrkdwn"
)

// Slack block types used in the payload.
const (
	slackBlockHeader  = "header"
	slackBlockContext = "context"
	slackBlockSection = "section"
)

// SlackText is a Slack text object: a plain_text or mrkdwn string. Emoji only
// matters for plain_text and is left out when unset.
type SlackText struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Emoji *bool  `json:"emoji,omitempty"`
}

// SlackBlock is one Block Kit block. Text is the block's main text, Fields the
// section fields and Elements the context elements.
type SlackBlock struct {
	Type     string      `json:"type"`
	Text     *SlackText  `json:"text,omitempty"`
	Fields   []SlackText `json:"fields,omitempty"`
	Elements []SlackText `json:"elements,omitempty"`
}

// slackBlocks renders a payload as Slack Block Kit: a header, the totals, one
// section per alert and, when the block cap drops alerts, a final context line
// pointing at the text field. It returns nil for an empty payload because Slack
// rejects an empty blocks array.
func slackBlocks(payload Payload) []SlackBlock {
	total := len(payload.Active) + len(payload.Resolved)
	if total == 0 {
		return nil
	}

	blocks := []SlackBlock{
		{
			Type: slackBlockHeader,
			Text: &SlackText{
				Type: slackPlainText,
				Text: truncateText(fmt.Sprintf("ATC alerts: %d active, %d resolved", len(payload.Active), len(payload.Resolved)), slackMaxHeaderRunes),
			},
		},
		slackContext(fmt.Sprintf("critical %d · warning %d · hosts %d",
			payload.Totals.Critical, payload.Totals.Warning, payload.Totals.Hosts)),
	}

	// Two blocks are already used and dropping an alert needs one more for the
	// "more in text" context, so at most slackMaxBlocks-3 sections fit.
	keep := total
	if capacity := slackMaxBlocks - len(blocks); keep > capacity {
		keep = capacity - 1
	}
	rendered := 0
	for _, alert := range payload.Active {
		if rendered == keep {
			break
		}
		blocks = append(blocks, slackAlertBlock("ACTIVE", alert))
		rendered++
	}
	for _, alert := range payload.Resolved {
		if rendered == keep {
			break
		}
		blocks = append(blocks, slackAlertBlock("RESOLVED", alert))
		rendered++
	}
	if dropped := total - rendered; dropped > 0 {
		blocks = append(blocks, slackContext(fmt.Sprintf("…and %d more in text", dropped)))
	}
	return blocks
}

// slackContext builds a context block with one mrkdwn element.
func slackContext(text string) SlackBlock {
	return SlackBlock{
		Type:     slackBlockContext,
		Elements: []SlackText{{Type: slackMrkdwn, Text: escapeMrkdwn(text)}},
	}
}

// slackAlertBlock builds one alert section. The identity line comes first and
// the message is truncated so the whole section text fits Slack's limit.
func slackAlertBlock(transition string, alert alertsapi.Alert) SlackBlock {
	header := fmt.Sprintf("*%s* [%s] %s\n%s · %s\n",
		transition,
		strings.ToUpper(severityLabel(alert.Severity)),
		slackLabel(alert.Hostname),
		slackLabel(alert.Kind),
		slackLabel(alert.Source),
	)
	header = escapeMrkdwn(header)

	remaining := slackMaxSectionRunes - len([]rune(header))
	if remaining <= 0 {
		return SlackBlock{Type: slackBlockSection, Text: &SlackText{Type: slackMrkdwn, Text: truncateText(header, slackMaxSectionRunes)}}
	}
	message := truncateText(escapeMrkdwn(alert.Message), remaining)
	return SlackBlock{Type: slackBlockSection, Text: &SlackText{Type: slackMrkdwn, Text: header + message}}
}

// slackLabel is the alert identity fallback: the trimmed value or "unknown".
func slackLabel(value string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return "unknown"
}

// escapeMrkdwn escapes the three characters Slack parses in mrkdwn text, so an
// alert message cannot inject a link, mention or command.
func escapeMrkdwn(text string) string {
	if !strings.ContainsAny(text, "&<>") {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
