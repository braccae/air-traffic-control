package bmc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// fakeRunner is an offline command runner: scripted output and errors, no
// host, no shell and no ipmitool.
type fakeRunner struct {
	calls []string
	fn    func(ctx context.Context, cmd string) (string, error)
}

func (f *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.fn == nil {
		return "", nil
	}
	return f.fn(ctx, cmd)
}

func linuxFacts() plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "server-1",
		OSFamily:         "linux",
		HostRoute:        "192.0.2.10",
		ActiveConnection: "connection/ssh",
	}
}

const mcInfoFixture = `Device ID                 : 32
Device Revision           : 1
Firmware Revision         : 4.10
IPMI Version              : 2.0
Manufacturer ID           : 10876
Manufacturer Name         : Super Micro Computer Inc.
Product ID                : 43707
Product Name              : X12 AST2600 BMC
`

const sensorListFixture = `CPU Temp         | 38.000     | degrees C  | ok
FAN1             | na         |            | na
PSU1             | disabled   |            | ns
Bad line without pipes
Too | few | columns
Inlet Temp       | 22.500     | degrees C  | ok
   | 5.000 | volts | ok
`

const fruPrintFixture = ` Chassis Type          : Rack Mount Chassis
 Board Mfg             : Super Micro Computer Inc.
 Board Product         : X12DPi-N6
 Board Serial          : ZM123456
 Product Manufacturer  : Super Micro Computer Inc.
 Product Name          : SYS-1029P-WTR
 Product Part Number   : SYS-1029P-WTR
 Product Serial        : S123456
`

func fullReadOutput() string {
	return "Chassis Power is on\n" +
		markerMC + "\n" + mcInfoFixture +
		markerSensors + "\n" + sensorListFixture +
		markerFRU + "\n" + fruPrintFixture
}

func TestMeta(t *testing.T) {
	meta := New().Meta()
	if meta.ID != "system/bmc" || meta.Kind != plugin.KindSystem || meta.Name != "bmc" {
		t.Errorf("meta = %+v", meta)
	}
	if meta.Label != "BMC / Out-of-band" || meta.Icon != "server" {
		t.Errorf("meta display = %+v", meta)
	}
	if meta.Description == "" {
		t.Error("description must not be empty")
	}
	if meta.Order <= 20 {
		t.Errorf("Order = %d, want after the clock plugin (20)", meta.Order)
	}
}

func TestCompatible(t *testing.T) {
	p := New()
	cases := []struct {
		name string
		h    plugin.HostFacts
		want bool
	}{
		{"linux", plugin.HostFacts{OSFamily: "linux"}, true},
		{"windows", plugin.HostFacts{OSFamily: "windows"}, false},
		{"router switch", plugin.HostFacts{OSFamily: "router_switch"}, false},
		{"darwin", plugin.HostFacts{OSFamily: "darwin"}, false},
		{"unknown", plugin.HostFacts{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Compatible(tc.h); got != tc.want {
				t.Errorf("Compatible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	if got := req.HostPackages["apt"]; len(got) != 1 || got[0] != "ipmitool" {
		t.Errorf("apt packages = %v", got)
	}
	if got := req.HostPackages["dnf"]; len(got) != 1 || got[0] != "ipmitool" {
		t.Errorf("dnf packages = %v", got)
	}
	if len(req.ControllerCollections) != 0 {
		t.Errorf("controller collections = %v, want none", req.ControllerCollections)
	}
}

func TestProbeNilRunner(t *testing.T) {
	det, err := New().Probe(context.Background(), nil, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeIPMIToolMissing(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) { return "", nil }}
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "ipmitool not found") {
		t.Errorf("detection = %+v", det)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls = %v, want only the command -v check", r.calls)
	}
}

func TestProbeCommandLookupError(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return "", errors.New("shell unavailable")
	}}
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeBMCUnreachable(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/bin/ipmitool", nil
		}
		return "", errors.New("Could not open device at /dev/ipmi0")
	}}
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "no BMC answered") {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeEmptyMCInfo(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/bin/ipmitool", nil
		}
		return "  \n", nil
	}}
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "empty mc info") {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeOnline(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/bin/ipmitool", nil
		}
		return mcInfoFixture, nil
	}}
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Fatalf("detection = %+v", det)
	}
	if !strings.Contains(det.Details, "4.10") || !strings.Contains(det.Details, "Super Micro") {
		t.Errorf("details = %q", det.Details)
	}
}

func TestProbeOnlineUnparsedIdentity(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "command -v") {
			return "/usr/bin/ipmitool", nil
		}
		return "opaque but non-empty\n", nil
	}}
	det, err := New().Probe(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || det.Details != "BMC responded to ipmitool mc info" {
		t.Errorf("detection = %+v", det)
	}
}

func TestReadNilRunner(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, linuxFacts()); err == nil {
		t.Fatal("Read with a nil runner must fail")
	}
}

func TestReadRunnerError(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return "", errors.New("ssh closed")
	}}
	if _, err := New().Read(context.Background(), r, linuxFacts()); err == nil || !strings.Contains(err.Error(), "ipmitool inventory") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadFullInventory(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return fullReadOutput(), nil
	}}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls = %d, want one batched command", len(r.calls))
	}
	if !strings.Contains(r.calls[0], "ipmitool power status") ||
		!strings.Contains(r.calls[0], "ipmitool mc info") ||
		!strings.Contains(r.calls[0], "ipmitool sensor list") ||
		!strings.Contains(r.calls[0], "ipmitool fru print") {
		t.Errorf("batched command = %q", r.calls[0])
	}

	payload, ok := got.(ReadPayload)
	if !ok {
		t.Fatalf("payload type = %T", got)
	}
	if !payload.ReadOnly || payload.Tool != "ipmitool" || payload.CollectedAt == "" {
		t.Errorf("payload metadata = %+v", payload)
	}
	if payload.Power.State != PowerOn {
		t.Errorf("power = %+v", payload.Power)
	}
	if payload.Controller.FirmwareRevision != "4.10" ||
		payload.Controller.Manufacturer != "Super Micro Computer Inc." ||
		payload.Controller.Product != "X12 AST2600 BMC" ||
		payload.Controller.IPMIVersion != "2.0" {
		t.Errorf("controller = %+v", payload.Controller)
	}
	if len(payload.Sensors) != 4 {
		t.Fatalf("sensors = %+v", payload.Sensors)
	}
	if !payload.Sensors[0].Available || payload.Sensors[0].Value == nil || *payload.Sensors[0].Value != 38 {
		t.Errorf("numeric sensor = %+v", payload.Sensors[0])
	}
	if payload.Sensors[1].Available || payload.Sensors[1].Reading != "na" || payload.Sensors[1].Status != "na" {
		t.Errorf("na sensor = %+v", payload.Sensors[1])
	}
	if payload.Sensors[2].Available || payload.Sensors[2].Reading != "disabled" {
		t.Errorf("disabled sensor = %+v", payload.Sensors[2])
	}
	if payload.Sensors[3].Name != "Inlet Temp" || payload.Sensors[3].Unit != "degrees C" {
		t.Errorf("inlet sensor = %+v", payload.Sensors[3])
	}
	if payload.FRU == nil || payload.FRU.ProductSerial != "S123456" ||
		payload.FRU.BoardProduct != "X12DPi-N6" || payload.FRU.ChassisType != "Rack Mount Chassis" {
		t.Errorf("fru = %+v", payload.FRU)
	}
	if len(payload.Warnings) != 0 {
		t.Errorf("warnings = %v", payload.Warnings)
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(string(raw), `"power"`) || !strings.Contains(string(raw), `"sensors"`) {
		t.Errorf("json = %s", raw)
	}
}

func TestReadPowerOff(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return "Chassis Power is off\n", nil
	}}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if payload.Power.State != PowerOff || payload.Power.Raw != "Chassis Power is off" {
		t.Errorf("power = %+v", payload.Power)
	}
	if len(payload.Warnings) != 0 {
		t.Errorf("warnings = %v", payload.Warnings)
	}
}

func TestReadPartialWarnings(t *testing.T) {
	output := "Chassis Power is on\n" +
		markerMC + "\nCould not open device at /dev/ipmi0\n" +
		markerSensors + "\nnot a sensor row\n" +
		markerFRU + "\nfru failed\n"
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return output, nil
	}}
	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	payload := got.(ReadPayload)
	if len(payload.Warnings) != 3 {
		t.Fatalf("warnings = %v, want 3", payload.Warnings)
	}
	for i, want := range []string{"mc info:", "sensor list:", "fru print:"} {
		if !strings.Contains(payload.Warnings[i], want) {
			t.Errorf("warning[%d] = %q, want prefix %q", i, payload.Warnings[i], want)
		}
	}
}

func TestReadNoBMCData(t *testing.T) {
	output := "Could not open device at /dev/ipmi0\n" +
		markerMC + "\nCould not open device at /dev/ipmi0\n" +
		markerSensors + "\nCould not open device at /dev/ipmi0\n" +
		markerFRU + "\nCould not open device at /dev/ipmi0\n"
	r := &fakeRunner{fn: func(context.Context, string) (string, error) {
		return output, nil
	}}
	_, err := New().Read(context.Background(), r, linuxFacts())
	if err == nil || !strings.Contains(err.Error(), "no BMC data readable") ||
		!strings.Contains(err.Error(), "Could not open device") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadEmptyOutput(t *testing.T) {
	r := &fakeRunner{fn: func(context.Context, string) (string, error) { return "", nil }}
	_, err := New().Read(context.Background(), r, linuxFacts())
	if err == nil || !strings.Contains(err.Error(), "ipmitool returned no output") {
		t.Fatalf("err = %v", err)
	}
}

func TestParsePowerStatus(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want PowerState
	}{
		{"on", "Chassis Power is on\n", PowerState{State: PowerOn, Raw: "Chassis Power is on"}},
		{"off", "Chassis Power is off\n", PowerState{State: PowerOff, Raw: "Chassis Power is off"}},
		{"unknown", "Chassis Power Control: Cycle\n", PowerState{State: PowerUnknown, Raw: "Chassis Power Control: Cycle"}},
		{"empty", "", PowerState{State: PowerUnknown}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parsePowerStatus(tc.in); got != tc.want {
				t.Errorf("parsePowerStatus(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseMCInfoFallbacks(t *testing.T) {
	info := parseMCInfo("Manufacturer ID : 123\nProduct ID : 456\nFirmware Revision :\nno colon here\n")
	if info.Manufacturer != "123" || info.Product != "456" {
		t.Errorf("info = %+v", info)
	}
	if info.FirmwareRevision != "" {
		t.Errorf("empty value must be skipped: %+v", info)
	}
	if info.empty() {
		t.Errorf("fallback identity must not be empty: %+v", info)
	}
	if !(ControllerInfo{}).empty() {
		t.Error("zero ControllerInfo must be empty")
	}
}

func TestControllerSummary(t *testing.T) {
	cases := []struct {
		name string
		in   ControllerInfo
		want string
	}{
		{"all", ControllerInfo{FirmwareRevision: "4.10", Manufacturer: "Super Micro", Product: "X12"}, "BMC firmware 4.10 · Super Micro · X12"},
		{"manufacturer only", ControllerInfo{Manufacturer: "Dell"}, "BMC Dell"},
		{"firmware and product", ControllerInfo{FirmwareRevision: "2.1", Product: "iDRAC"}, "BMC firmware 2.1 · iDRAC"},
		{"none", ControllerInfo{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.summary(); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseSensorListEmpty(t *testing.T) {
	if got := parseSensorList(""); len(got) != 0 {
		t.Errorf("sensors = %v", got)
	}
}

func TestParseFRUPrint(t *testing.T) {
	if got := parseFRUPrint(""); got != nil {
		t.Errorf("empty fru = %+v, want nil", got)
	}
	if got := parseFRUPrint("no colon\nProduct Name :\nUnknown Key : value\n"); got != nil {
		t.Errorf("unrecognized fru = %+v, want nil", got)
	}
	got := parseFRUPrint(fruPrintFixture)
	if got == nil || got.ProductManufacturer != "Super Micro Computer Inc." || got.ProductName != "SYS-1029P-WTR" {
		t.Errorf("fru = %+v", got)
	}
}

func TestSplitSections(t *testing.T) {
	sections := splitSections(fullReadOutput())
	if !strings.Contains(sections[markerPower], "Chassis Power is on") {
		t.Errorf("power = %q", sections[markerPower])
	}
	if !strings.Contains(sections[markerMC], "Firmware Revision") {
		t.Errorf("mc = %q", sections[markerMC])
	}
	if !strings.Contains(sections[markerSensors], "CPU Temp") {
		t.Errorf("sensors = %q", sections[markerSensors])
	}
	if !strings.Contains(sections[markerFRU], "Product Serial") {
		t.Errorf("fru = %q", sections[markerFRU])
	}

	onlyPower := splitSections("Chassis Power is on\n")
	if onlyPower[markerPower] != "Chassis Power is on" {
		t.Errorf("power = %q", onlyPower[markerPower])
	}
	if onlyPower[markerMC] != "" || onlyPower[markerSensors] != "" || onlyPower[markerFRU] != "" {
		t.Errorf("missing markers must leave empty sections: %+v", onlyPower)
	}

	spaced := splitSections("Chassis Power is on\n  " + markerMC + "  \nDevice ID : 32\n")
	if !strings.Contains(spaced[markerMC], "Device ID") {
		t.Errorf("spaced marker not recognized: %+v", spaced)
	}
}

func TestReadCommandIsFixedArgv(t *testing.T) {
	cmd := readCommand()
	for _, want := range []string{
		"ipmitool power status",
		markerMC, "ipmitool mc info",
		markerSensors, "ipmitool sensor list",
		markerFRU, "ipmitool fru print",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("read command %q missing %q", cmd, want)
		}
	}
	if strings.Contains(cmd, "$(") || strings.Contains(cmd, "`") {
		t.Errorf("read command must not use command substitution: %q", cmd)
	}
}

func TestIPMICommandString(t *testing.T) {
	if got := (ipmiCommand{"ipmitool", "mc", "info"}).String(); got != "ipmitool mc info" {
		t.Errorf("String = %q", got)
	}
}
