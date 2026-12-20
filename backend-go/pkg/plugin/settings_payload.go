package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// DecodeSettingsValuesPayload decodes a settings write body. Two shapes are
// accepted: a wrapped object {"values": {...}} and a flat object of field name
// to value. A null (or absent) "values" key means the body is flat, and the
// literal "values" key is dropped so it can never reach field validation. An
// empty body decodes to an empty map; malformed JSON is an error.
func DecodeSettingsValuesPayload(body io.Reader) (map[string]any, error) {
	if body == nil {
		return map[string]any{}, nil
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if values, ok := payload["values"]; ok && values != nil {
		wrapped, isObject := values.(map[string]any)
		if !isObject {
			return nil, fmt.Errorf(`settings "values" must be a JSON object`)
		}
		return wrapped, nil
	}
	delete(payload, "values")
	return payload, nil
}
