package readonlyapi

import "testing"

// TestSanitizeLogFilterSinceBranches covers every `since` shorthand group plus
// the safe free-form fallback, so the normalisation table stays pinned.
func TestSanitizeLogFilterSinceBranches(t *testing.T) {
	cases := []struct{ in, want string }{
		{"15m", "15 minutes ago"},
		{"15 minutes ago", "15 minutes ago"},
		{"6h", "6 hours ago"},
		{"7d", "7 days ago"},
		{"7 days ago", "7 days ago"},
		{"2026-01-02 03:04:05", "2026-01-02 03:04:05"},
	}

	for _, c := range cases {
		if got := sanitizeLogFilter(map[string]string{"since": c.in}).Since; got != c.want {
			t.Errorf("since %q = %q, want %q", c.in, got, c.want)
		}
	}
}
