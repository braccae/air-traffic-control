package bmc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

const redfishRootJSON = `{
  "RedfishVersion": "1.15.0",
  "Vendor": "Supermicro",
  "Product": "X12 AST2600 BMC",
  "Systems": {"Members": [{"@odata.id": "/redfish/v1/Systems/1"}]},
  "Managers": {"Members": [{"@odata.id": "/redfish/v1/Managers/1"}]},
  "Chassis": {"Members": [{"@odata.id": "/redfish/v1/Chassis/1"}]}
}`

const redfishSystemJSON = `{
  "PowerState": "On",
  "Manufacturer": "Supermicro",
  "Model": "SYS-1029P-WTR",
  "SerialNumber": "S123456",
  "SKU": "SKU-1"
}`

const redfishManagerJSON = `{
  "FirmwareVersion": "01.73.12",
  "Manufacturer": "Supermicro",
  "Model": "AST2600"
}`

const redfishThermalJSON = `{
  "Temperatures": [
    {"Name": "CPU Temp", "ReadingCelsius": 38.5, "Status": {"State": "Enabled"}},
    {"Name": "Inlet Temp", "ReadingCelsius": 22, "Status": {"State": "Enabled"}},
    {"Name": "FAN1", "ReadingCelsius": null, "Status": {"State": ""}}
  ]
}`

// redfishFacts builds host facts with a Redfish endpoint plus extra overrides.
func redfishFacts(baseURL string, extra map[string]string) plugin.HostFacts {
	h := linuxFacts()
	h.Overrides = map[string]string{OverrideRedfishURL: baseURL}
	for k, v := range extra {
		h.Overrides[k] = v
	}
	return h
}

// probeRunnerFail has ipmitool installed but no reachable local BMC.
func probeRunnerFail() *fakeRunner {
	return &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/bin/ipmitool", nil
		}
		return "", errors.New("Could not open device at /dev/ipmi0")
	}}
}

func probeRunnerOK() *fakeRunner {
	return &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/bin/ipmitool", nil
		}
		return mcInfoFixture, nil
	}}
}

func readRunnerOK() *fakeRunner {
	return &fakeRunner{fn: func(context.Context, string) (string, error) { return fullReadOutput(), nil }}
}

func readRunnerFail() *fakeRunner {
	return &fakeRunner{fn: func(context.Context, string) (string, error) {
		return "", errors.New("ssh closed")
	}}
}

// redfishHandler serves the fixture paths; override replaces a path's answer.
func redfishHandler(hits *atomic.Int32, override map[string]http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fn, ok := override[r.URL.Path]; ok {
			fn(w, r)
			return
		}
		switch r.URL.Path {
		case "/redfish/v1":
			io.WriteString(w, redfishRootJSON)
		case "/redfish/v1/Systems/1":
			io.WriteString(w, redfishSystemJSON)
		case "/redfish/v1/Managers/1":
			io.WriteString(w, redfishManagerJSON)
		case "/redfish/v1/Chassis/1/Thermal":
			io.WriteString(w, redfishThermalJSON)
		default:
			http.NotFound(w, r)
		}
	}
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

func TestRedfishDisabledKeepsIPMITool(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := New()
	h := linuxFacts() // no Redfish override at all
	det, err := p.Probe(context.Background(), probeRunnerOK(), h)
	if err != nil || !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("Probe = %+v, %v", det, err)
	}
	got, err := p.Read(context.Background(), readRunnerOK(), h)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if payload := got.(ReadPayload); payload.Tool != "ipmitool" {
		t.Errorf("tool = %q, want ipmitool", payload.Tool)
	}
	if hits.Load() != 0 {
		t.Errorf("HTTP requests = %d, want none", hits.Load())
	}
}

func TestRedfishProbeOnline(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, nil))
	defer srv.Close()

	det, err := New().Probe(context.Background(), probeRunnerFail(), redfishFacts(srv.URL, nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("detection = %+v", det)
	}
	for _, want := range []string{"1.15.0", "Supermicro", "X12 AST2600 BMC"} {
		if !strings.Contains(det.Details, want) {
			t.Errorf("details = %q, missing %q", det.Details, want)
		}
	}
}

func TestRedfishProbeUnauthorizedFallsBack(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, map[string]http.HandlerFunc{
		"/redfish/v1": status(http.StatusUnauthorized),
	}))
	defer srv.Close()
	h := redfishFacts(srv.URL, nil)

	det, err := New().Probe(context.Background(), probeRunnerOK(), h)
	if err != nil || !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("fallback Probe = %+v, %v", det, err)
	}

	det, err = New().Probe(context.Background(), probeRunnerFail(), h)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("detection = %+v", det)
	}
	for _, want := range []string{"redfish:", "HTTP 401", "ipmitool:", "no BMC answered"} {
		if !strings.Contains(det.Error, want) {
			t.Errorf("error = %q, missing %q", det.Error, want)
		}
	}
}

func TestRedfishBasicAuthFromEnv(t *testing.T) {
	const password = "hunter2-redfish"
	var hits atomic.Int32
	fixtures := redfishHandler(&hits, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "admin" || pass != password {
			t.Errorf("basic auth = %q/%q ok=%v", user, pass, ok)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fixtures(w, r)
	}))
	defer srv.Close()

	p := New()
	p.getenv = func(name string) string {
		if name == "BMC_TEST_PASSWORD" {
			return password
		}
		return ""
	}
	h := redfishFacts(srv.URL, map[string]string{
		OverrideRedfishUser:        "admin",
		OverrideRedfishPasswordEnv: "BMC_TEST_PASSWORD",
	})

	det, err := p.Probe(context.Background(), probeRunnerFail(), h)
	if err != nil || !det.Detected {
		t.Fatalf("Probe = %+v, %v", det, err)
	}
	if strings.Contains(det.Details, password) {
		t.Errorf("details leaked the password: %q", det.Details)
	}

	got, err := p.Read(context.Background(), readRunnerFail(), h)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	for _, text := range []string{string(raw), strings.Join(payload.Warnings, "\n")} {
		if strings.Contains(text, password) {
			t.Errorf("payload or warning leaked the password: %q", text)
		}
	}

	// A 401 must not leak the password either.
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer unauthorized.Close()
	det, err = p.Probe(context.Background(), probeRunnerFail(), redfishFacts(unauthorized.URL, map[string]string{
		OverrideRedfishUser:        "admin",
		OverrideRedfishPasswordEnv: "BMC_TEST_PASSWORD",
	}))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !strings.Contains(det.Error, "HTTP 401") || strings.Contains(det.Error, password) {
		t.Errorf("error = %q", det.Error)
	}
}

func TestRedfishReadInventory(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, nil))
	defer srv.Close()

	got, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(srv.URL, nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if payload.Tool != "redfish" || !payload.ReadOnly || payload.CollectedAt == "" {
		t.Errorf("metadata = %+v", payload)
	}
	if payload.Power.State != PowerOn || payload.Power.Raw != "On" {
		t.Errorf("power = %+v", payload.Power)
	}
	if payload.FRU == nil || payload.FRU.ProductManufacturer != "Supermicro" ||
		payload.FRU.ProductName != "SYS-1029P-WTR" || payload.FRU.ProductSerial != "S123456" ||
		payload.FRU.ProductPartNumber != "SKU-1" {
		t.Errorf("fru = %+v", payload.FRU)
	}
	if payload.Controller.FirmwareRevision != "01.73.12" ||
		payload.Controller.Manufacturer != "Supermicro" || payload.Controller.Product != "AST2600" {
		t.Errorf("controller = %+v", payload.Controller)
	}
	if len(payload.Sensors) != 3 {
		t.Fatalf("sensors = %+v", payload.Sensors)
	}
	if s := payload.Sensors[0]; s.Name != "CPU Temp" || s.Reading != "38.5" || s.Unit != "degrees C" ||
		s.Status != "Enabled" || !s.Available || s.Value == nil || *s.Value != 38.5 {
		t.Errorf("sensor[0] = %+v", s)
	}
	if s := payload.Sensors[2]; s.Available || s.Value != nil || s.Reading != "na" || s.Status != "unknown" {
		t.Errorf("sensor[2] = %+v", s)
	}
	if len(payload.Warnings) != 0 {
		t.Errorf("warnings = %v", payload.Warnings)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(string(raw), `"tool":"redfish"`) {
		t.Errorf("json = %s", raw)
	}
}

func TestRedfishReadPartialWarnings(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, map[string]http.HandlerFunc{
		"/redfish/v1/Systems/1": status(http.StatusInternalServerError),
	}))
	defer srv.Close()

	got, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(srv.URL, nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if len(payload.Warnings) != 1 || !strings.Contains(payload.Warnings[0], "systems:") ||
		!strings.Contains(payload.Warnings[0], "HTTP 500") {
		t.Fatalf("warnings = %v", payload.Warnings)
	}
	if payload.Controller.FirmwareRevision != "01.73.12" || len(payload.Sensors) != 3 {
		t.Errorf("other sections lost: %+v", payload)
	}
}

func TestRedfishReadBadJSON(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, map[string]http.HandlerFunc{
		"/redfish/v1/Systems/1": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{not json") },
		"/redfish/v1/Managers/1": func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `[1,2,3]`) // valid JSON, not an object
		},
	}))
	defer srv.Close()

	got, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(srv.URL, nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if len(payload.Warnings) != 2 {
		t.Fatalf("warnings = %v, want 2", payload.Warnings)
	}
	if !strings.Contains(payload.Warnings[0], "systems:") || !strings.Contains(payload.Warnings[1], "managers:") {
		t.Errorf("warnings = %v", payload.Warnings)
	}
	if len(payload.Sensors) != 3 {
		t.Errorf("thermal section lost: %+v", payload.Sensors)
	}
}

func TestRedfishRequestTimeout(t *testing.T) {
	const password = "hunter2-timeout"
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	p := New()
	p.getenv = func(string) string { return password }
	h := redfishFacts(srv.URL, map[string]string{
		OverrideRedfishUser:        "admin",
		OverrideRedfishPasswordEnv: "BMC_TEST_PASSWORD",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := p.probeRedfish(ctx, h)
	if err == nil {
		t.Fatal("blocked request must time out")
	}
	if strings.Contains(err.Error(), password) {
		t.Errorf("timeout error leaked the password: %q", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("took %v, want a prompt timeout", elapsed)
	}
}

func TestRedfishTLSVerification(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(redfishHandler(&hits, nil))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the deliberate failed handshake is expected
	srv.StartTLS()
	defer srv.Close()

	det, err := New().Probe(context.Background(), probeRunnerFail(), redfishFacts(srv.URL, nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected {
		t.Errorf("self-signed certificate must fail verification: %+v", det)
	}
	if !strings.Contains(det.Error, "redfish:") || !strings.Contains(det.Error, "ipmitool:") {
		t.Errorf("error = %q", det.Error)
	}

	for _, value := range []string{"true", "1"} {
		det, err := New().Probe(context.Background(), probeRunnerFail(), redfishFacts(srv.URL, map[string]string{
			OverrideRedfishInsecure: value,
		}))
		if err != nil || !det.Detected || det.Status != "ONLINE" {
			t.Errorf("insecure=%q detection = %+v, %v", value, det, err)
		}
	}
}

func TestRedfishClientHardening(t *testing.T) {
	for _, insecure := range []bool{false, true} {
		t.Run(fmt.Sprintf("insecure=%v", insecure), func(t *testing.T) {
			client := redfishClient(redfishConfig{insecure: insecure})
			if client.Timeout != redfishRequestTimeout {
				t.Errorf("Timeout = %v, want %v", client.Timeout, redfishRequestTimeout)
			}
			if client.CheckRedirect == nil {
				t.Fatal("CheckRedirect is nil")
			}
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/next", nil)
			if err := client.CheckRedirect(req, []*http.Request{req}); !errors.Is(err, http.ErrUseLastResponse) {
				t.Errorf("CheckRedirect err = %v, want http.ErrUseLastResponse", err)
			}
			if !insecure {
				if client.Transport != nil {
					t.Errorf("secure Transport = %#v, want default (nil)", client.Transport)
				}
				return
			}
			transport, ok := client.Transport.(*http.Transport)
			if !ok || transport.TLSClientConfig == nil || !transport.TLSClientConfig.InsecureSkipVerify {
				t.Errorf("insecure Transport = %#v, want InsecureSkipVerify", client.Transport)
			}
		})
	}
}

func TestRedfishDoesNotFollowRedirect(t *testing.T) {
	const password = "hunter2-redirect"
	var targetHits atomic.Int32
	var targetAuth atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		if _, _, ok := r.BasicAuth(); ok {
			targetAuth.Store(true)
		}
		io.WriteString(w, `{}`)
	}))
	defer target.Close()

	for _, path := range []string{"/redfish/v1", "/redfish/v1/Systems"} {
		t.Run(path, func(t *testing.T) {
			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/leak", http.StatusFound)
			}))
			defer redirector.Close()

			cfg := redfishConfig{baseURL: redirector.URL, user: "admin", password: password}
			var out map[string]any
			err := getJSON(context.Background(), redfishClient(cfg), cfg, path, &out)
			if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
				t.Fatalf("err = %v, want HTTP 302", err)
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("error leaked the password: %q", err)
			}
			if targetHits.Load() != 0 {
				t.Errorf("redirect target requests = %d, want 0", targetHits.Load())
			}
			if targetAuth.Load() {
				t.Error("redirect target received Basic Auth")
			}
		})
	}

	// The plugin-level probe surfaces the 3xx as an error without contacting
	// the redirect target.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leak", http.StatusFound)
	}))
	defer redirector.Close()
	p := New()
	p.getenv = func(string) string { return password }
	det, err := p.Probe(context.Background(), probeRunnerFail(), redfishFacts(redirector.URL, map[string]string{
		OverrideRedfishUser:        "admin",
		OverrideRedfishPasswordEnv: "BMC_TEST_PASSWORD",
	}))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || !strings.Contains(det.Error, "HTTP 302") {
		t.Fatalf("detection = %+v, want HTTP 302", det)
	}
	if targetHits.Load() != 0 {
		t.Errorf("redirect target requests = %d, want 0", targetHits.Load())
	}
}

func TestRedfishInvalidURL(t *testing.T) {
	const password = "hunter2-invalid"
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		io.WriteString(w, redfishRootJSON)
	}))
	defer srv.Close()

	cases := []struct {
		name string
		url  string
		want string
	}{
		{"scheme", "ftp://bmc.example", "http or https"},
		{"no host", "https://", "no host"},
		{"userinfo", strings.Replace(srv.URL, "http://", "http://user:"+password+"@", 1), "userinfo"},
		{"fragment", "https://bmc.example/#frag", "fragment"},
		{"unparsable", "http://[::1", "not a valid URL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New()
			p.getenv = func(string) string { return password }
			h := redfishFacts(tc.url, map[string]string{
				OverrideRedfishUser:        "admin",
				OverrideRedfishPasswordEnv: "BMC_TEST_PASSWORD",
			})
			det, err := p.Probe(context.Background(), probeRunnerFail(), h)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if det.Detected || !strings.Contains(det.Error, "redfish:") || !strings.Contains(det.Error, tc.want) {
				t.Errorf("detection = %+v, want reason %q", det, tc.want)
			}
			if strings.Contains(det.Error, password) {
				t.Errorf("error leaked the password: %q", det.Error)
			}
		})
	}
	if hits.Load() != 0 {
		t.Errorf("HTTP requests = %d, want none for invalid URLs", hits.Load())
	}
}

func TestRedfishEmptyCollections(t *testing.T) {
	var hits atomic.Int32
	emptyRoot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		io.WriteString(w, `{"RedfishVersion": "1.0"}`)
	}))
	defer emptyRoot.Close()

	_, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(emptyRoot.URL, nil))
	if err == nil || !strings.Contains(err.Error(), "no BMC data readable over Redfish") ||
		!strings.Contains(err.Error(), "systems:") {
		t.Fatalf("err = %v", err)
	}

	// A non-path member is rejected rather than turned into another host.
	badRef := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1":
			io.WriteString(w, `{"Systems": {"Members": [{"@odata.id": "http://evil.example/x"}]},
				"Managers": {"Members": [{"@odata.id": "//evil.example/y"}]},
				"Chassis": {"Members": [{"@odata.id": "/redfish/v1/Chassis/1"}]}}`)
		case "/redfish/v1/Chassis/1/Thermal":
			io.WriteString(w, redfishThermalJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer badRef.Close()

	got, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(badRef.URL, nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if len(payload.Warnings) != 2 {
		t.Errorf("warnings = %v, want two rejected collections", payload.Warnings)
	}
	if payload.Power.State != PowerUnknown || payload.FRU != nil || !payload.Controller.empty() {
		t.Errorf("unexpected data: %+v", payload)
	}
	if len(payload.Sensors) != 3 {
		t.Errorf("thermal sensors = %+v", payload.Sensors)
	}
}

func TestRedfishReadFallsBackWithWarning(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, map[string]http.HandlerFunc{
		"/redfish/v1": status(http.StatusInternalServerError),
	}))
	defer srv.Close()
	h := redfishFacts(srv.URL, nil)

	got, err := New().Read(context.Background(), readRunnerOK(), h)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if payload.Tool != "ipmitool" {
		t.Errorf("tool = %q, want the pure ipmitool payload", payload.Tool)
	}
	if len(payload.Warnings) != 1 || !strings.Contains(payload.Warnings[0], "redfish unavailable:") ||
		!strings.Contains(payload.Warnings[0], "HTTP 500") {
		t.Errorf("warnings = %v", payload.Warnings)
	}

	_, err = New().Read(context.Background(), readRunnerFail(), h)
	if err == nil || !strings.Contains(err.Error(), "redfish:") || !strings.Contains(err.Error(), "ipmitool:") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedfishReadNotConfigured(t *testing.T) {
	p := New()
	if _, err := p.readRedfish(context.Background(), linuxFacts()); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("readRedfish err = %v", err)
	}
	if _, err := p.probeRedfish(context.Background(), linuxFacts()); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("probeRedfish err = %v", err)
	}

	invalid := redfishFacts("ftp://bmc.example", nil)
	if _, err := p.readRedfish(context.Background(), invalid); err == nil || !strings.Contains(err.Error(), "http or https") {
		t.Errorf("readRedfish invalid err = %v", err)
	}
	if _, err := p.probeRedfish(context.Background(), invalid); err == nil || !strings.Contains(err.Error(), "http or https") {
		t.Errorf("probeRedfish invalid err = %v", err)
	}
}

func TestRedfishPasswordEnvEmpty(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, nil))
	defer srv.Close()

	p := New()
	p.getenv = func(string) string { return "" }
	h := redfishFacts(srv.URL, map[string]string{
		OverrideRedfishUser:        "admin",
		OverrideRedfishPasswordEnv: "BMC_TEST_MISSING",
	})
	det, err := p.Probe(context.Background(), probeRunnerFail(), h)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !strings.Contains(det.Error, "BMC_TEST_MISSING") || !strings.Contains(det.Error, "redfish:") {
		t.Errorf("detection = %+v", det)
	}
	if hits.Load() != 0 {
		t.Errorf("HTTP requests = %d, want none without a password", hits.Load())
	}
}

func TestRedfishParseConfigDefaults(t *testing.T) {
	h := redfishFacts("https://bmc.example/", map[string]string{
		OverrideRedfishInsecure: "false",
	})
	cfg, err := parseRedfishConfig(h, func(string) string { return "" })
	if err != nil {
		t.Fatalf("parseRedfishConfig: %v", err)
	}
	if cfg.baseURL != "https://bmc.example" || cfg.insecure || cfg.user != "" || cfg.password != "" {
		t.Errorf("cfg = %+v", cfg)
	}

	// The nil getter falls back to the process environment.
	t.Setenv("BMC_TEST_PASSWORD", "from-env")
	h = redfishFacts("https://bmc.example", map[string]string{OverrideRedfishPasswordEnv: "BMC_TEST_PASSWORD"})
	cfg, err = parseRedfishConfig(h, nil)
	if err != nil || cfg.password != "from-env" {
		t.Errorf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestRedfishBool(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"true", true}, {"TRUE", true}, {"1", true}, {" true ", true},
		{"false", false}, {"0", false}, {"", false}, {"yes", false},
	} {
		if got := redfishBool(tc.in); got != tc.want {
			t.Errorf("redfishBool(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestRedfishServiceRootSummary(t *testing.T) {
	cases := []struct {
		name string
		root redfishServiceRoot
		want string
	}{
		{"all", redfishServiceRoot{RedfishVersion: "1.15", Vendor: "Supermicro", Product: "X12"}, "Redfish 1.15 · Supermicro · X12"},
		{"version only", redfishServiceRoot{RedfishVersion: "1.15"}, "Redfish 1.15"},
		{"vendor only", redfishServiceRoot{Vendor: "Dell"}, "Dell"},
		{"none", redfishServiceRoot{}, "Redfish answered"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.root.summary(); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRedfishPowerState(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"On", PowerOn}, {"off", PowerOff}, {"PoweringOn", PowerUnknown}, {"", PowerUnknown},
	} {
		if got := (redfishSystem{PowerState: tc.in}).power().State; got != tc.want {
			t.Errorf("power(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGetJSONRequestError(t *testing.T) {
	var out map[string]any
	err := getJSON(context.Background(), &http.Client{}, redfishConfig{baseURL: "http://127.0.0.1:1"}, "\n", &out)
	if err == nil || !strings.Contains(err.Error(), "redfish GET") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedfishRequestError(t *testing.T) {
	// Nothing listens on port 1: client.Do fails before any response.
	var out map[string]any
	err := getJSON(context.Background(), &http.Client{}, redfishConfig{baseURL: "http://127.0.0.1:1"}, "/redfish/v1", &out)
	if err == nil || !strings.Contains(err.Error(), "redfish GET /redfish/v1") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedfishReadNamespacedWarnings(t *testing.T) {
	// Thermal 404 leaves power/controller/fru intact with one warning.
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, map[string]http.HandlerFunc{
		"/redfish/v1/Chassis/1/Thermal": status(http.StatusNotFound),
	}))
	defer srv.Close()

	got, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(srv.URL, nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if len(payload.Warnings) != 1 || !strings.Contains(payload.Warnings[0], "thermal:") ||
		!strings.Contains(payload.Warnings[0], "HTTP 404") {
		t.Errorf("warnings = %v", payload.Warnings)
	}
	if payload.Power.State != PowerOn || payload.FRU == nil || payload.Controller.empty() {
		t.Errorf("other sections lost: %+v", payload)
	}
	if len(payload.Sensors) != 0 {
		t.Errorf("sensors = %v, want none", payload.Sensors)
	}
}

func TestRedfishReadNoUsableData(t *testing.T) {
	// The service root answers but every section is empty: an error, not a
	// healthy empty payload.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redfish/v1" {
			io.WriteString(w, `{"Systems": {"Members": [{"@odata.id": "/redfish/v1/Systems/1"}]},
				"Managers": {"Members": [{"@odata.id": "/redfish/v1/Managers/1"}]},
				"Chassis": {"Members": [{"@odata.id": "/redfish/v1/Chassis/1"}]}}`)
			return
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	_, err := New().Read(context.Background(), readRunnerFail(), redfishFacts(srv.URL, nil))
	if err == nil || !strings.Contains(err.Error(), "no BMC data readable over Redfish") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedfishReadServiceRootError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(redfishHandler(&hits, map[string]http.HandlerFunc{
		"/redfish/v1": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "not-json") },
	}))
	defer srv.Close()

	if _, err := New().readRedfish(context.Background(), redfishFacts(srv.URL, nil)); err == nil ||
		!strings.Contains(err.Error(), "decode JSON") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedfishGetJSONStatusOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Secret", "header-value")
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "body-secret")
	}))
	defer srv.Close()

	var out map[string]any
	err := getJSON(context.Background(), &http.Client{}, redfishConfig{baseURL: srv.URL}, "/redfish/v1", &out)
	if err == nil || err.Error() != "redfish GET /redfish/v1: HTTP 502" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "body-secret") || strings.Contains(err.Error(), "header-value") {
		t.Errorf("error leaked body or headers: %q", err)
	}
}
