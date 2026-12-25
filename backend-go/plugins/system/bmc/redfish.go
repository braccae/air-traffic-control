package bmc

// Redfish is the second, read-only transport of system/bmc. A node whose
// overrides configure a Redfish endpoint is read over HTTPS (or HTTP) with
// fixed GET requests only; there is no power-control action here. When the
// endpoint is not configured, or does not answer, bmc.go keeps the unchanged
// ipmitool path.

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

const (
	// OverrideRedfishURL is the base URL of the BMC Redfish service. Empty or
	// unset disables the Redfish transport.
	OverrideRedfishURL = "redfish_url"
	// OverrideRedfishUser is the HTTP basic-auth username.
	OverrideRedfishUser = "redfish_user"
	// OverrideRedfishPasswordEnv names the environment variable holding the
	// basic-auth password. The value is never logged or put in a URL.
	OverrideRedfishPasswordEnv = "redfish_password_env"
	// OverrideRedfishInsecure skips TLS certificate verification when it is
	// "true" or "1". BMCs commonly ship self-signed certificates, so this is a
	// deliberate opt-in rather than the default.
	OverrideRedfishInsecure = "redfish_insecure"

	// redfishRequestTimeout bounds one HTTP request. The caller's context can
	// shorten it but never extend it.
	redfishRequestTimeout = 5 * time.Second
	// redfishMaxBody caps the response body read per request (2 MiB).
	redfishMaxBody = 2 << 20
	// redfishTool is the payload "tool" value for this transport.
	redfishTool = "redfish"
	// redfishServiceRootPath is the fixed Redfish entry point.
	redfishServiceRootPath = "/redfish/v1"
)

// redfishConfig is a validated per-host Redfish endpoint. A zero value (empty
// baseURL) means "disabled": the node has no Redfish override.
//
// The constructor is parseRedfishConfig, not redfishConfig: a Go package
// cannot declare a type and a function with the same name.
type redfishConfig struct {
	baseURL  string
	user     string
	password string
	insecure bool
}

// enabled reports whether a Redfish endpoint was configured.
func (c redfishConfig) enabled() bool { return c.baseURL != "" }

// parseRedfishConfig validates the Redfish overrides. An empty redfish_url is
// the disabled case and is not an error. Errors name the problem but never
// echo the URL (it may carry a password in userinfo) or the password value.
func parseRedfishConfig(h plugin.HostFacts, getenv func(string) string) (redfishConfig, error) {
	raw := strings.TrimSpace(h.Overrides[OverrideRedfishURL])
	if raw == "" {
		return redfishConfig{}, nil
	}

	u, err := url.Parse(raw)
	if err != nil {
		return redfishConfig{}, fmt.Errorf("redfish_url is not a valid URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return redfishConfig{}, fmt.Errorf("redfish_url must use the http or https scheme")
	}
	if u.Host == "" {
		return redfishConfig{}, fmt.Errorf("redfish_url has no host")
	}
	if u.User != nil {
		return redfishConfig{}, fmt.Errorf("redfish_url must not contain userinfo; set redfish_user and redfish_password_env instead")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return redfishConfig{}, fmt.Errorf("redfish_url must not contain a fragment")
	}

	cfg := redfishConfig{
		baseURL:  strings.TrimRight(raw, "/"),
		user:     strings.TrimSpace(h.Overrides[OverrideRedfishUser]),
		insecure: redfishBool(h.Overrides[OverrideRedfishInsecure]),
	}
	if envName := strings.TrimSpace(h.Overrides[OverrideRedfishPasswordEnv]); envName != "" {
		if getenv == nil {
			getenv = os.Getenv
		}
		password := getenv(envName)
		if password == "" {
			return redfishConfig{}, fmt.Errorf("redfish password environment variable %q is empty or unset", envName)
		}
		cfg.password = password
	}
	return cfg, nil
}

// redfishBool interprets the boolean override: only "true" and "1" (any case)
// turn a flag on, everything else keeps the safe default.
func redfishBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return true
	}
	return false
}

// redfishClient returns the HTTP client for cfg. The default client verifies
// the BMC certificate; redfish_insecure is the documented opt-in for the
// self-signed certificates BMCs usually ship.
//
// Redirects are never followed: following one would re-send the Basic Auth
// header and the request to whatever target the BMC points at, leaking
// credentials and allowing redirect-based SSRF. The client timeout is defense
// in depth; getJSON's request context already bounds each call.
func redfishClient(cfg redfishConfig) *http.Client {
	checkRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if !cfg.insecure {
		return &http.Client{
			Timeout:       redfishRequestTimeout,
			CheckRedirect: checkRedirect,
		}
	}
	return &http.Client{
		Timeout:       redfishRequestTimeout,
		CheckRedirect: checkRedirect,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // deliberate redfish_insecure opt-in
		},
	}
}

// getJSON performs one fixed-path GET and decodes a JSON body into out. Only
// the HTTP status is reported on failure: the body and headers never reach an
// error string. The path is always a package constant or a server-provided
// @odata.id, never host input.
func getJSON(ctx context.Context, client *http.Client, cfg redfishConfig, path string, out any) error {
	reqCtx, cancel := context.WithTimeout(ctx, redfishRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(cfg.baseURL, "/")+path, nil)
	if err != nil {
		return fmt.Errorf("redfish GET %s: %w", path, err)
	}
	if cfg.user != "" {
		req.SetBasicAuth(cfg.user, cfg.password)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("redfish GET %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("redfish GET %s: HTTP %d", path, resp.StatusCode)
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, redfishMaxBody)).Decode(out); err != nil {
		return fmt.Errorf("redfish GET %s: decode JSON: %w", path, err)
	}
	return nil
}

// redfishRef is one @odata.id member of a Redfish collection.
type redfishRef struct {
	ODataID string `json:"@odata.id"`
}

// redfishCollection is the Members envelope shared by Systems, Managers and
// Chassis.
type redfishCollection struct {
	Members []redfishRef `json:"Members"`
}

// firstRef returns the first member path, or "" when the collection is empty
// or the member is not a usable absolute path. Rejecting anything that does
// not start with a single "/" keeps a malformed BMC response from turning the
// request into a different host.
func firstRef(c redfishCollection) string {
	if len(c.Members) == 0 {
		return ""
	}
	ref := strings.TrimSpace(c.Members[0].ODataID)
	if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") {
		return ""
	}
	return ref
}

// redfishServiceRoot is the subset of /redfish/v1 this plugin reads.
type redfishServiceRoot struct {
	RedfishVersion string            `json:"RedfishVersion"`
	Vendor         string            `json:"Vendor"`
	Product        string            `json:"Product"`
	Systems        redfishCollection `json:"Systems"`
	Managers       redfishCollection `json:"Managers"`
	Chassis        redfishCollection `json:"Chassis"`
}

// summary renders the probe badge, omitting empty parts.
func (r redfishServiceRoot) summary() string {
	parts := make([]string, 0, 3)
	if v := strings.TrimSpace(r.RedfishVersion); v != "" {
		parts = append(parts, "Redfish "+v)
	}
	if v := strings.TrimSpace(r.Vendor); v != "" {
		parts = append(parts, v)
	}
	if v := strings.TrimSpace(r.Product); v != "" {
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		return "Redfish answered"
	}
	return strings.Join(parts, " · ")
}

// redfishSystem is the subset of a Systems member this plugin reads.
type redfishSystem struct {
	PowerState   string `json:"PowerState"`
	Manufacturer string `json:"Manufacturer"`
	Model        string `json:"Model"`
	SerialNumber string `json:"SerialNumber"`
	SKU          string `json:"SKU"`
}

// power maps Redfish PowerState onto the payload's on/off/unknown values.
func (s redfishSystem) power() PowerState {
	raw := strings.TrimSpace(s.PowerState)
	state := PowerUnknown
	switch strings.ToLower(raw) {
	case "on":
		state = PowerOn
	case "off":
		state = PowerOff
	}
	return PowerState{State: state, Raw: raw}
}

// fru maps the system identity onto the existing FRU summary, or nil when the
// BMC reported none of the fields.
func (s redfishSystem) fru() *FRUSummary {
	summary := FRUSummary{
		ProductManufacturer: strings.TrimSpace(s.Manufacturer),
		ProductName:         strings.TrimSpace(s.Model),
		ProductPartNumber:   strings.TrimSpace(s.SKU),
		ProductSerial:       strings.TrimSpace(s.SerialNumber),
	}
	if summary == (FRUSummary{}) {
		return nil
	}
	return &summary
}

// redfishManager is the subset of a Managers member this plugin reads.
type redfishManager struct {
	FirmwareVersion string `json:"FirmwareVersion"`
	Manufacturer    string `json:"Manufacturer"`
	Model           string `json:"Model"`
}

// controller maps the manager identity onto the existing controller block.
func (m redfishManager) controller() ControllerInfo {
	return ControllerInfo{
		FirmwareRevision: strings.TrimSpace(m.FirmwareVersion),
		Manufacturer:     strings.TrimSpace(m.Manufacturer),
		Product:          strings.TrimSpace(m.Model),
	}
}

// redfishTemperature is one entry of a Thermal resource.
type redfishTemperature struct {
	Name           string   `json:"Name"`
	ReadingCelsius *float64 `json:"ReadingCelsius"`
	Status         struct {
		State string `json:"State"`
	} `json:"Status"`
}

// sensor maps a temperature onto the existing Sensor shape. A missing reading
// stays available=false with "na", exactly like an ipmitool na row.
func (t redfishTemperature) sensor() Sensor {
	sensor := Sensor{
		Name:      strings.TrimSpace(t.Name),
		Reading:   "na",
		Unit:      "degrees C",
		Status:    "unknown",
		Available: t.ReadingCelsius != nil,
	}
	if state := strings.TrimSpace(t.Status.State); state != "" {
		sensor.Status = state
	}
	if t.ReadingCelsius != nil {
		value := *t.ReadingCelsius
		sensor.Value = &value
		sensor.Reading = strconv.FormatFloat(value, 'f', -1, 64)
	}
	return sensor
}

// redfishThermal is the subset of a Chassis Thermal resource this plugin reads.
type redfishThermal struct {
	Temperatures []redfishTemperature `json:"Temperatures"`
}

// sensors maps every temperature, returning a non-nil slice so the payload
// keeps its JSON array shape.
func (t redfishThermal) sensors() []Sensor {
	sensors := make([]Sensor, 0, len(t.Temperatures))
	for _, temperature := range t.Temperatures {
		sensors = append(sensors, temperature.sensor())
	}
	return sensors
}

// redfishConfig resolves the overrides with the plugin's injectable getter.
func (p *Plugin) redfishConfig(h plugin.HostFacts) (redfishConfig, error) {
	getenv := p.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return parseRedfishConfig(h, getenv)
}

// probeRedfish asks the Redfish service root for its version and identity.
func (p *Plugin) probeRedfish(ctx context.Context, h plugin.HostFacts) (plugin.Detection, error) {
	cfg, err := p.redfishConfig(h)
	if err != nil {
		return plugin.Detection{}, err
	}
	if !cfg.enabled() {
		return plugin.Detection{}, fmt.Errorf("redfish is not configured")
	}

	var root redfishServiceRoot
	if err := getJSON(ctx, redfishClient(cfg), cfg, redfishServiceRootPath, &root); err != nil {
		return plugin.Detection{}, err
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: root.summary()}, nil
}

// readRedfish collects the same inventory as the ipmitool path over Redfish.
// Each sub-read is independent: a failure becomes one warning and the other
// sections stay intact. It never mixes in ipmitool output; the fallback in
// bmc.go only runs when this returns an error.
func (p *Plugin) readRedfish(ctx context.Context, h plugin.HostFacts) (ReadPayload, error) {
	cfg, err := p.redfishConfig(h)
	if err != nil {
		return ReadPayload{}, err
	}
	if !cfg.enabled() {
		return ReadPayload{}, fmt.Errorf("redfish is not configured")
	}

	client := redfishClient(cfg)
	payload := ReadPayload{
		Tool:        redfishTool,
		Power:       PowerState{State: PowerUnknown},
		Sensors:     []Sensor{},
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		ReadOnly:    true,
	}
	var warnings []string

	var root redfishServiceRoot
	if err := getJSON(ctx, client, cfg, redfishServiceRootPath, &root); err != nil {
		return ReadPayload{}, err
	}

	if path := firstRef(root.Systems); path == "" {
		warnings = append(warnings, "systems: collection has no usable member")
	} else {
		var system redfishSystem
		if err := getJSON(ctx, client, cfg, path, &system); err != nil {
			warnings = append(warnings, "systems: "+err.Error())
		} else {
			payload.Power = system.power()
			payload.FRU = system.fru()
		}
	}

	if path := firstRef(root.Managers); path == "" {
		warnings = append(warnings, "managers: collection has no usable member")
	} else {
		var manager redfishManager
		if err := getJSON(ctx, client, cfg, path, &manager); err != nil {
			warnings = append(warnings, "managers: "+err.Error())
		} else {
			payload.Controller = manager.controller()
		}
	}

	if path := firstRef(root.Chassis); path == "" {
		warnings = append(warnings, "chassis: collection has no usable member")
	} else {
		var thermal redfishThermal
		if err := getJSON(ctx, client, cfg, strings.TrimRight(path, "/")+"/Thermal", &thermal); err != nil {
			warnings = append(warnings, "thermal: "+err.Error())
		} else {
			payload.Sensors = thermal.sensors()
		}
	}

	payload.Warnings = warnings
	powerOK := payload.Power.State == PowerOn || payload.Power.State == PowerOff
	if !powerOK && payload.Controller.empty() && len(payload.Sensors) == 0 && payload.FRU == nil {
		reason := "no sections answered"
		if len(warnings) > 0 {
			reason = warnings[0]
		}
		return ReadPayload{}, fmt.Errorf("no BMC data readable over Redfish: %s", reason)
	}
	return payload, nil
}
