package hostcache

import "testing"

// TestParseMemTotalFreeStyleSubGiB covers the free -m fallback when the
// reported total is below one GiB: it must clamp to 1 instead of returning 0.
func TestParseMemTotalFreeStyleSubGiB(t *testing.T) {
	if got := parseMemTotal("Mem: 0"); got != 1 {
		t.Fatalf(`parseMemTotal("Mem: 0") = %d, want 1`, got)
	}
}
