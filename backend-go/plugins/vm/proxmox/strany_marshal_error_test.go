package proxmox

import "testing"

func TestStrAnyMarshalFailureFallsBackToFmt(t *testing.T) {
	// A complex number is not JSON-encodable, so strAny must fall back to the
	// fmt representation instead of dropping the value.
	if got, want := strAny(complex(1, 2)), "(1+2i)"; got != want {
		t.Errorf("strAny(complex) = %q, want %q", got, want)
	}
}
