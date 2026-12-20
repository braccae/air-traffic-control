package assistant

import (
	"encoding/json"
	"testing"
)

func TestObjectSchemaNilProperties(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal(objectSchema(nil), &schema); err != nil {
		t.Fatalf("objectSchema(nil) is not valid JSON: %v", err)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) != 0 {
		t.Fatalf("properties = %#v, want an empty object", schema["properties"])
	}
	if _, has := schema["required"]; has {
		t.Fatalf("required = %#v, want it omitted when nothing is required", schema["required"])
	}
	if schema["type"] != "object" || schema["additionalProperties"] != false {
		t.Fatalf("schema = %#v, want type object with additionalProperties false", schema)
	}
}
