package nodeapi

import "testing"

// TestParseObjectRejectsMalformedInput covers the decoder error branches of
// ParseObject: a truncated object, a truncated value, a non-object document and
// a mismatched closing delimiter.
func TestParseObjectRejectsMalformedInput(t *testing.T) {
	cases := []string{
		`{"a":1`,  // EOF while closing the object
		`{"a":`,   // EOF while decoding a value
		`[1]`,     // top-level array, not an object
		`null`,    // top-level null, not an object
		`{"a":1]`, // closing delimiter does not match the opening brace
	}
	for _, in := range cases {
		obj, err := ParseObject([]byte(in))
		if err == nil {
			t.Errorf("ParseObject(%q) = %+v, want an error", in, obj)
		}
	}
}
