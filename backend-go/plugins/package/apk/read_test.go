package apk_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/package/apk"
)

// ctxAwareRunner fails with the context error once the context is canceled,
// mirroring how a real SSH runner aborts an in-flight command.
type ctxAwareRunner struct{}

func (ctxAwareRunner) RunCommand(ctx context.Context, _ string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "ok", nil
}

func TestApkPlugin_ReadEmptyOutput(t *testing.T) {
	p := apk.New()
	got, err := p.Read(context.Background(), &fakeRunner{output: "  \n\t\n"}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}

	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}
	if m["updatesCount"] != 0 || m["rebootRequired"] != false || m["rawOutput"] != "" {
		t.Errorf("unexpected empty-output payload: %+v", m)
	}
	if updates, ok := m["updates"].([]apk.PackageUpdateEntry); !ok || len(updates) != 0 {
		t.Errorf("expected empty updates slice, got %#v", m["updates"])
	}
}

func TestApkPlugin_ReadParsesNoisyOutput(t *testing.T) {
	sample := "Installed:                                Available:\r\n" +
		"WARNING: ignoring unsupported repository <foo>\r\n" +
		"musl-1.2.4_git20230717-r1                < 1.2.4_git20230717-r2\r\n" +
		"libcrypto3-3.1.4-r1                      < 3.1.4-r2 [https://example.invalid/community]\r\n" +
		"alpine-base                             < 3.19.1-r0\r\n" +
		"not an update line\r\n"

	p := apk.New()
	got, err := p.Read(context.Background(), &fakeRunner{output: sample}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}

	m := got.(map[string]any)
	updates, ok := m["updates"].([]apk.PackageUpdateEntry)
	if !ok {
		t.Fatalf("expected []PackageUpdateEntry, got %T", m["updates"])
	}
	if len(updates) != 3 || m["updatesCount"] != 3 {
		t.Fatalf("expected 3 parsed updates, got %+v", updates)
	}

	if updates[0].Name != "musl" || updates[0].CurrentVersion != "1.2.4_git20230717-r1" ||
		updates[0].NewVersion != "1.2.4_git20230717-r2" || !updates[0].Security {
		t.Errorf("unexpected musl entry: %+v", updates[0])
	}
	if updates[1].Name != "libcrypto3" || updates[1].NewVersion != "3.1.4-r2" || !updates[1].Security {
		t.Errorf("expected crypto package to be security-flagged with repository tag stripped, got %+v", updates[1])
	}
	if updates[2].Name != "alpine-base" || updates[2].CurrentVersion != "" || updates[2].NewVersion != "3.19.1-r0" {
		t.Errorf("unexpected versionless entry: %+v", updates[2])
	}
	if m["rebootRequired"] != true {
		t.Errorf("expected rebootRequired=true because musl is a critical package, got %v", m["rebootRequired"])
	}
	if !strings.Contains(m["rawOutput"].(string), "musl-1.2.4") {
		t.Errorf("expected raw output to be preserved and trimmed, got %q", m["rawOutput"])
	}
}

func TestApkPlugin_ReadContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := apk.New()
	_, err := p.Read(ctx, ctxAwareRunner{}, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected wrapped context.Canceled, got %v", err)
	}
	if !strings.Contains(err.Error(), "apk version check failed") {
		t.Errorf("expected apk version check error prefix, got %v", err)
	}

	det, probeErr := p.Probe(ctx, ctxAwareRunner{}, plugin.HostFacts{OSFamily: "linux"})
	if probeErr != nil {
		t.Fatalf("Probe should report failures through Detection, got error %v", probeErr)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "context canceled") {
		t.Errorf("expected UNAVAILABLE detection carrying the context error, got %+v", det)
	}
}
