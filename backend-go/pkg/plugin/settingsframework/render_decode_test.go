package settingsframework

import (
	"reflect"
	"strings"
	"testing"
)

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

func TestDecodeValuesPayload_Wrapped(t *testing.T) {
	values, err := decodeValuesPayload(strings.NewReader(`{"values":{"mode":"manual","retries":12}}`))
	if err != nil {
		t.Fatalf("decodeValuesPayload wrapped error: %v", err)
	}
	want := map[string]any{"mode": "manual", "retries": float64(12)}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("decodeValuesPayload wrapped = %#v, want %#v", values, want)
	}
}

func TestDecodeValuesPayload_Flat(t *testing.T) {
	values, err := decodeValuesPayload(strings.NewReader(`{"mode":"manual","retries":12}`))
	if err != nil {
		t.Fatalf("decodeValuesPayload flat error: %v", err)
	}
	want := map[string]any{"mode": "manual", "retries": float64(12)}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("decodeValuesPayload flat = %#v, want %#v", values, want)
	}
}

// A null "values" key means the payload is flat; the literal key is dropped.
func TestDecodeValuesPayload_NullValuesIsFlatAndRemoved(t *testing.T) {
	values, err := decodeValuesPayload(strings.NewReader(`{"values":null,"mode":"manual"}`))
	if err != nil {
		t.Fatalf("decodeValuesPayload null values error: %v", err)
	}
	want := map[string]any{"mode": "manual"}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("decodeValuesPayload null values = %#v, want %#v", values, want)
	}
}

func TestDecodeValuesPayload_MalformedJSON(t *testing.T) {
	if _, err := decodeValuesPayload(strings.NewReader(`{"mode":`)); err == nil {
		t.Fatal("expected malformed JSON to return an error")
	}
}
