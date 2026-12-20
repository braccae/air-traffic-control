package digest

import (
	"fmt"
	"strings"
)

// Markdown renders r as a deterministic Markdown report: no clock reads, no
// map iteration (severities are emitted in the fixed severityOrder) and a
// fixed section order. An empty section prints one fixed sentence instead of
// an empty list, so no bullet is ever emitted without content.
func Markdown(r Report) string {
	var b strings.Builder

	b.WriteString("# Weekly digest\n\n")
	fmt.Fprintf(&b, "Window: %s to %s (%dh)\n\n", r.Since, r.GeneratedAt, r.WindowHours)

	b.WriteString("## What changed\n\n")
	if len(r.Alerts.Top) == 0 && r.Alerts.Fired == 0 && r.Alerts.Resolved == 0 {
		b.WriteString("Nothing changed.\n\n")
	} else {
		fmt.Fprintf(&b, "%d fired, %d resolved.\n\n", r.Alerts.Fired, r.Alerts.Resolved)
		fmt.Fprintf(&b, "By severity: %s.\n\n", severitySummary(r.Alerts.BySeverity))
		for _, a := range r.Alerts.Top {
			fmt.Fprintf(&b, "- %s [%s] %s on %s: %s (%s)\n",
				a.RecordedAt, a.Severity, a.Kind, a.Hostname, a.Message, a.Transition)
		}
		b.WriteString("\n")
	}

	b.WriteString("## What is aging\n\n")
	if len(r.Hosts.Stale) == 0 && len(r.Tasks.Stuck) == 0 {
		b.WriteString("Nothing is aging.\n\n")
	} else {
		for _, h := range r.Hosts.Stale {
			fmt.Fprintf(&b, "- Stale host %s (%s), last updated %s\n", h.Name, h.Status, h.UpdatedAt)
		}
		for _, t := range r.Tasks.Stuck {
			fmt.Fprintf(&b, "- Stuck task %s on %s (%s since %s): %s\n",
				t.ID, t.NodeTarget, t.Status, t.StartedAt, t.Description)
		}
		b.WriteString("\n")
	}

	b.WriteString("## What needs attention\n\n")
	if len(r.Attention) == 0 && r.HiddenAttention == 0 {
		b.WriteString("Nothing needs attention.\n\n")
	} else {
		for _, a := range r.Attention {
			fmt.Fprintf(&b, "- %s %s %s: %s\n", strings.ToUpper(a.Severity), a.Kind, a.Host, a.Message)
		}
		if r.HiddenAttention > 0 {
			fmt.Fprintf(&b, "(+%d more not shown)\n", r.HiddenAttention)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Fleet\n\n")
	fmt.Fprintf(&b, "Hosts: %d total, %d online, %d not online.\n",
		r.Hosts.Total, r.Hosts.Online, r.Hosts.NotOnline)
	fmt.Fprintf(&b, "Tasks: %d running, %d failed.\n", r.Tasks.Running, r.Tasks.Failed)

	return b.String()
}

// severitySummary formats the severity counts in the fixed severityOrder.
func severitySummary(bySeverity map[string]int) string {
	parts := make([]string, 0, len(severityOrder))
	for _, severity := range severityOrder {
		parts = append(parts, fmt.Sprintf("%s %d", severity, bySeverity[severity]))
	}
	return strings.Join(parts, ", ")
}
