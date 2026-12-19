package cockpit

import (
	"encoding/json"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestPrivilegeStatus_JSONRoundTrip(t *testing.T) {
	original := PrivilegeStatus{
		Method:     ElevationSudo,
		Active:     true,
		User:       "core",
		CanElevate: true,
	}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), `"error"`) {
		t.Errorf("expected empty error to be omitted, got %s", data)
	}

	var decoded PrivilegeStatus
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != original {
		t.Errorf("expected %+v, got %+v", original, decoded)
	}

	withError := PrivilegeStatus{Method: ElevationNone, User: "guest", Error: "no elevation available"}
	data, err = json.Marshal(withError)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"error":"no elevation available"`) {
		t.Errorf("expected error field in JSON, got %s", data)
	}
}

func TestBridgeSession_ElevationAccessors(t *testing.T) {
	session := NewBridgeSession(&mockSSHRunner{}, ssh.Config{User: "core"})
	if got := session.GetElevationMethod(); got != ElevationNone {
		t.Errorf("expected default ElevationNone, got %s", got)
	}
	session.SetElevationMethod(ElevationDoas)
	if got := session.GetElevationMethod(); got != ElevationDoas {
		t.Errorf("expected ElevationDoas, got %s", got)
	}
}

func TestBridgeSession_WrapElevatedUsesSessionState(t *testing.T) {
	session := NewBridgeSession(&mockSSHRunner{}, ssh.Config{User: "apps"})
	if got, want := session.WrapElevated("systemctl status nginx"), "systemctl status nginx"; got != want {
		t.Errorf("expected %q with no elevation, got %q", want, got)
	}

	session.SetElevationMethod(ElevationRun0)
	if got, want := session.WrapElevated("sudo systemctl status nginx"), "run0 --background=no systemctl status nginx"; got != want {
		t.Errorf("expected %q, got %q", want, got)
	}

	rootSession := NewBridgeSession(&mockSSHRunner{}, ssh.Config{User: "root"})
	rootSession.SetElevationMethod(ElevationSudo)
	if got, want := rootSession.WrapElevated("sudo systemctl reboot"), "systemctl reboot"; got != want {
		t.Errorf("expected %q for root, got %q", want, got)
	}
}
