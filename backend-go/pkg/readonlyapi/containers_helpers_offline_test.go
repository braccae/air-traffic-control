package readonlyapi

import (
	"encoding/json"
	"testing"
)

// TestConcatJSONArraysMalformedInput pins the nil-result guard: when both inputs
// fail to decode the concatenation is an empty JSON array, never "null".
func TestConcatJSONArraysMalformedInput(t *testing.T) {
	got := concatJSONArrays(json.RawMessage("not-json"), nil)
	if string(got) != "[]" {
		t.Fatalf("concatJSONArrays = %s, want []", got)
	}
}
