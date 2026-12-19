package settingsframework

import "testing"

func TestDecodeValuesPayload_NilReader(t *testing.T) {
	values, err := decodeValuesPayload(nil)
	if err != nil {
		t.Fatalf("decodeValuesPayload(nil) error: %v", err)
	}
	if values == nil {
		t.Fatal("decodeValuesPayload(nil) = nil, want an empty map")
	}
	if len(values) != 0 {
		t.Fatalf("decodeValuesPayload(nil) = %v, want an empty map", values)
	}
}
