package bootc

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// noisyStatusOutput prefixes the JSON document with stderr text, mirroring the
// runner merging stderr into stdout.
const noisyStatusOutput = `warning: could not read composefs metadata
{"kind":"BootcHost","status":{"booted":{"image":{"image":{"image":"quay.io/org/os:1"},"version":"1"}},"staged":null,"rollback":null}}`

// TestRead_IsolatesJSONFromStderrNoise proves Read strips leading stderr noise
// before unmarshalling and records the isolated document as rawOutput.
func TestRead_IsolatesJSONFromStderrNoise(t *testing.T) {
	got, err := New().Read(context.Background(), &fakeRunner{output: noisyStatusOutput}, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	assertField(t, got, "currentImage", "quay.io/org/os:1")
	assertField(t, got, "currentImageVersion", "1")

	m := got.(map[string]any)
	raw, _ := m["rawOutput"].(string)
	if !strings.HasPrefix(raw, "{") {
		t.Errorf("rawOutput = %q, want it to start at the JSON document", raw)
	}
}

// TestImageRefOf_EmptyReferenceIsNone covers a deployment whose image object is
// present but carries no reference: it must report "none", never a fake value.
func TestImageRefOf_EmptyReferenceIsNone(t *testing.T) {
	if got := imageRefOf(&bootcBootEntry{}); got != "none" {
		t.Errorf("imageRefOf(empty entry) = %q, want none", got)
	}
	if got := imageRefOf(&bootcBootEntry{Image: bootcImageStatus{Image: bootcImageRef{Image: "   "}}}); got != "none" {
		t.Errorf("imageRefOf(whitespace ref) = %q, want none", got)
	}
	if got := imageRefOf(&bootcBootEntry{Image: bootcImageStatus{Image: bootcImageRef{Image: " quay.io/org/os:1 "}}}); got != "quay.io/org/os:1" {
		t.Errorf("imageRefOf(trimmed ref) = %q, want trimmed reference", got)
	}
}

// TestRead_EmptyImageReference_ReportsNone covers the same empty-reference
// case through Read so the emitted payload stays honest.
func TestRead_EmptyImageReference_ReportsNone(t *testing.T) {
	r := &fakeRunner{output: `{"status":{"booted":{"image":{"image":{"image":""}}},"staged":null,"rollback":null}}`}

	got, err := New().Read(context.Background(), r, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	assertField(t, got, "currentImage", "none")
	assertField(t, got, "currentImageDigest", "")
}
