package alertnotify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/alertsapi"
)

// blockText returns a block's main text, failing when it has none.
func blockText(t *testing.T, block SlackBlock) string {
	t.Helper()
	if block.Text == nil {
		t.Fatalf("block %q has no text", block.Type)
	}
	return block.Text.Text
}

// countSections returns how many section blocks a rendered payload has.
func countSections(blocks []SlackBlock) int {
	sections := 0
	for _, block := range blocks {
		if block.Type == slackBlockSection {
			sections++
		}
	}
	return sections
}

func TestSlackBlocksActiveOnly(t *testing.T) {
	payload := Payload{
		Active: []alertsapi.Alert{
			alert("h1", "pve-1", alertsapi.SeverityCritical, "pool_usage", "tank", "pool tank is 96.0% full"),
		},
		Resolved: []alertsapi.Alert{},
		Totals:   alertsapi.Totals{Critical: 1, Hosts: 1},
	}

	blocks := slackBlocks(payload)
	if len(blocks) != 3 {
		t.Fatalf("got %d blocks, want 3", len(blocks))
	}

	header := blocks[0]
	if header.Type != slackBlockHeader || header.Text == nil || header.Text.Type != slackPlainText {
		t.Fatalf("header = %+v, want a plain_text header block", header)
	}
	if got := header.Text.Text; got != "ATC alerts: 1 active, 0 resolved" {
		t.Fatalf("header text = %q", got)
	}

	contextLine := blocks[1]
	if contextLine.Type != slackBlockContext || len(contextLine.Elements) != 1 {
		t.Fatalf("context = %+v, want one element", contextLine)
	}
	if got := contextLine.Elements[0].Text; got != "critical 1 · warning 0 · hosts 1" {
		t.Fatalf("context text = %q", got)
	}

	section := blocks[2]
	if section.Type != slackBlockSection || section.Text == nil || section.Text.Type != slackMrkdwn {
		t.Fatalf("section = %+v, want a mrkdwn section block", section)
	}
	want := "*ACTIVE* [CRITICAL] pve-1\npool_usage · tank\npool tank is 96.0% full"
	if got := blockText(t, section); got != want {
		t.Fatalf("section text = %q, want %q", got, want)
	}
}

func TestSlackBlocksResolvedOnly(t *testing.T) {
	payload := Payload{
		Active: []alertsapi.Alert{},
		Resolved: []alertsapi.Alert{
			alert("h2", "pve-2", alertsapi.SeverityWarning, "ups_on_battery", "ups0", "on battery"),
		},
		Totals: alertsapi.Totals{Warning: 1, Hosts: 1},
	}

	blocks := slackBlocks(payload)
	if len(blocks) != 3 {
		t.Fatalf("got %d blocks, want 3", len(blocks))
	}
	if got := blocks[0].Text.Text; got != "ATC alerts: 0 active, 1 resolved" {
		t.Fatalf("header text = %q", got)
	}
	want := "*RESOLVED* [WARNING] pve-2\nups_on_battery · ups0\non battery"
	if got := blockText(t, blocks[2]); got != want {
		t.Fatalf("section text = %q, want %q", got, want)
	}
}

func TestSlackBlocksMixedKeepsActiveBeforeResolved(t *testing.T) {
	payload := Payload{
		Active: []alertsapi.Alert{
			alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", "full"),
		},
		Resolved: []alertsapi.Alert{
			alert("h2", "pve-2", alertsapi.SeverityWarning, "ups_on_battery", "ups0", "on battery"),
		},
		Totals: alertsapi.Totals{Critical: 1, Warning: 1, Hosts: 2},
	}

	blocks := slackBlocks(payload)
	if len(blocks) != 4 {
		t.Fatalf("got %d blocks, want 4", len(blocks))
	}
	if got := blocks[0].Text.Text; got != "ATC alerts: 1 active, 1 resolved" {
		t.Fatalf("header text = %q", got)
	}
	if !strings.HasPrefix(blockText(t, blocks[2]), "*ACTIVE*") {
		t.Fatalf("first section = %q, want the active alert", blockText(t, blocks[2]))
	}
	if !strings.HasPrefix(blockText(t, blocks[3]), "*RESOLVED*") {
		t.Fatalf("second section = %q, want the resolved alert", blockText(t, blocks[3]))
	}
}

func TestSlackBlocksEscapesMrkdwn(t *testing.T) {
	payload := Payload{
		Active: []alertsapi.Alert{
			alert("h1", "host<1>", alertsapi.SeverityWarning, "disk_usage", "/", `<b> & "quotes"`),
		},
		Resolved: []alertsapi.Alert{},
	}

	got := blockText(t, slackBlocks(payload)[2])
	if strings.Contains(got, "<b>") {
		t.Fatalf("section text kept raw angle brackets: %q", got)
	}
	for _, want := range []string{`host&lt;1&gt;`, `&lt;b&gt; &amp; "quotes"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("section text %q misses %q", got, want)
		}
	}
}

func TestSlackBlocksTruncatesLongMessage(t *testing.T) {
	payload := Payload{
		Active: []alertsapi.Alert{
			alert("h1", "pve-1", alertsapi.SeverityCritical, "disk_usage", "/", strings.Repeat("x", 10000)),
		},
		Resolved: []alertsapi.Alert{},
	}

	got := blockText(t, slackBlocks(payload)[2])
	if runes := len([]rune(got)); runes != slackMaxSectionRunes {
		t.Fatalf("section has %d runes, want exactly the %d limit", runes, slackMaxSectionRunes)
	}
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Fatal("section does not end with the truncation marker")
	}
	if !strings.HasPrefix(got, "*ACTIVE* [CRITICAL] pve-1\ndisk_usage · /\n") {
		t.Fatalf("section lost its identity line: %q", got[:60])
	}
}

// TestSlackBlocksTruncatesOverlongHeader covers the guard for an identity line
// that alone exceeds the section limit (only synthetic alerts can do this).
func TestSlackBlocksTruncatesOverlongHeader(t *testing.T) {
	payload := Payload{
		Active: []alertsapi.Alert{
			alert("h1", strings.Repeat("h", 4000), alertsapi.SeverityWarning, "disk_usage", "/", "message"),
		},
		Resolved: []alertsapi.Alert{},
	}

	got := blockText(t, slackBlocks(payload)[2])
	if runes := len([]rune(got)); runes > slackMaxSectionRunes {
		t.Fatalf("section has %d runes, want at most %d", runes, slackMaxSectionRunes)
	}
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Fatal("section does not end with the truncation marker")
	}
}

func TestSlackBlocksMissingIdentityIsUnknown(t *testing.T) {
	payload := Payload{
		Active:   []alertsapi.Alert{{Message: "anonymous"}},
		Resolved: []alertsapi.Alert{},
	}

	got := blockText(t, slackBlocks(payload)[2])
	want := "*ACTIVE* [UNKNOWN] unknown\nunknown · unknown\nanonymous"
	if got != want {
		t.Fatalf("section text = %q, want %q", got, want)
	}
}

func TestSlackBlocksEmptyIsNil(t *testing.T) {
	if blocks := slackBlocks(Payload{}); blocks != nil {
		t.Fatalf("empty payload = %+v, want nil blocks", blocks)
	}
	if blocks := slackBlocks(Payload{Active: []alertsapi.Alert{}, Resolved: []alertsapi.Alert{}, Totals: alertsapi.Totals{Critical: 3}}); blocks != nil {
		t.Fatalf("totals-only payload = %+v, want nil blocks", blocks)
	}
}

func TestSlackBlocksCap(t *testing.T) {
	many := func(count int) []alertsapi.Alert {
		alerts := make([]alertsapi.Alert, 0, count)
		for i := 0; i < count; i++ {
			alerts = append(alerts, alert(fmt.Sprintf("h%02d", i), "host", alertsapi.SeverityWarning, "disk_usage", fmt.Sprintf("/mnt/%02d", i), "full"))
		}
		return alerts
	}

	t.Run("sixty alerts", func(t *testing.T) {
		blocks := slackBlocks(Payload{Active: many(60), Resolved: []alertsapi.Alert{}})
		if len(blocks) != slackMaxBlocks {
			t.Fatalf("got %d blocks, want exactly %d", len(blocks), slackMaxBlocks)
		}
		if got := countSections(blocks); got != slackMaxBlocks-3 {
			t.Fatalf("got %d sections, want %d", got, slackMaxBlocks-3)
		}
		last := blocks[len(blocks)-1]
		if last.Type != slackBlockContext || len(last.Elements) != 1 {
			t.Fatalf("last block = %+v, want the more-in-text context", last)
		}
		if got := last.Elements[0].Text; got != "…and 13 more in text" {
			t.Fatalf("last context text = %q, want %q", got, "…and 13 more in text")
		}
	})

	t.Run("sixty resolved alerts", func(t *testing.T) {
		blocks := slackBlocks(Payload{Active: []alertsapi.Alert{}, Resolved: many(60)})
		if len(blocks) != slackMaxBlocks {
			t.Fatalf("got %d blocks, want exactly %d", len(blocks), slackMaxBlocks)
		}
		last := blocks[len(blocks)-1]
		if last.Type != slackBlockContext || last.Elements[0].Text != "…and 13 more in text" {
			t.Fatalf("last block = %+v, want the more-in-text context", last)
		}
	})

	t.Run("exactly fits", func(t *testing.T) {
		blocks := slackBlocks(Payload{Active: many(slackMaxBlocks - 2), Resolved: []alertsapi.Alert{}})
		if len(blocks) != slackMaxBlocks {
			t.Fatalf("got %d blocks, want %d", len(blocks), slackMaxBlocks)
		}
		if got := countSections(blocks); got != slackMaxBlocks-2 {
			t.Fatalf("got %d sections, want %d with nothing dropped", got, slackMaxBlocks-2)
		}
	})

	t.Run("one over reserves the context", func(t *testing.T) {
		blocks := slackBlocks(Payload{Active: many(slackMaxBlocks - 1), Resolved: []alertsapi.Alert{}})
		if len(blocks) != slackMaxBlocks {
			t.Fatalf("got %d blocks, want %d", len(blocks), slackMaxBlocks)
		}
		last := blocks[len(blocks)-1]
		if last.Type != slackBlockContext || last.Elements[0].Text != "…and 2 more in text" {
			t.Fatalf("last block = %+v, want the two-more context", last)
		}
	})
}

func TestPayloadJSONCarriesTextAndBlocks(t *testing.T) {
	payload := Payload{
		Active:   []alertsapi.Alert{alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full")},
		Resolved: []alertsapi.Alert{},
		Totals:   alertsapi.Totals{Warning: 1, Hosts: 1},
	}
	payload.Text = truncateText(renderText(payload), DefaultMaxTextRunes)
	payload.Blocks = slackBlocks(payload)

	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var text string
	if err := json.Unmarshal(decoded["text"], &text); err != nil {
		t.Fatalf("text field: %v", err)
	}
	if text != payload.Text {
		t.Fatalf("marshalled text = %q, want the unchanged %q", text, payload.Text)
	}
	if _, ok := decoded["blocks"]; !ok {
		t.Fatalf("body misses blocks: %s", body)
	}

	// A payload without blocks keeps the field out of the wire body.
	body, err = json.Marshal(Payload{Text: "only text"})
	if err != nil {
		t.Fatalf("marshal without blocks: %v", err)
	}
	if strings.Contains(string(body), `"blocks"`) {
		t.Fatalf("nil blocks were marshalled: %s", body)
	}
}

func TestWebhookPayloadCarriesBlocks(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "pve-1", alertsapi.SeverityWarning, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)

	if out := n.RunOnce(context.Background()); out.Err != nil || !out.Delivered {
		t.Fatalf("tick = %+v", out)
	}
	payload := hook.lastPayload(t)
	if len(payload.Blocks) != 3 || payload.Blocks[0].Type != slackBlockHeader {
		t.Fatalf("blocks = %+v, want the header, context and one section", payload.Blocks)
	}
	if payload.Text == "" {
		t.Fatal("text is empty, want the unchanged plain summary next to blocks")
	}
}
