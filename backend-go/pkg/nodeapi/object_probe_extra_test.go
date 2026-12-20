package nodeapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestObjectNilAndErrorPaths(t *testing.T) {
	if _, err := ParseObject([]byte("")); err == nil {
		t.Error("empty input must fail to parse")
	}
	if _, err := ParseObject([]byte(`{"a":1`)); err == nil {
		t.Error("truncated object must fail to parse")
	}

	var nilObj *Object
	if _, ok := nilObj.Get("x"); ok {
		t.Error("Get on a nil object must report absence")
	}
	if _, ok := nilObj.GetString("x"); ok {
		t.Error("GetString on a nil object must report absence")
	}
	if nilObj.Has("x") {
		t.Error("Has on a nil object must be false")
	}
	nilObj.Delete("x") // must not panic
	if b, err := nilObj.MarshalJSON(); err != nil || string(b) != "null" {
		t.Errorf("MarshalJSON(nil) = %q, %v", b, err)
	}
	if c := nilObj.Clone(); c == nil || len(c.Keys()) != 0 {
		t.Errorf("Clone(nil) = %+v, want an empty object", c)
	}

	var empty Object
	empty.Set("k", json.RawMessage("1")) // lazily initialises vals
	if got := empty.Keys(); len(got) != 1 || got[0] != "k" {
		t.Errorf("Keys after lazy Set = %v", got)
	}
	if err := empty.SetJSON("bad", make(chan int)); err == nil {
		t.Error("SetJSON of an unmarshalable value must fail")
	}

	// A key recorded without a value marshals as null instead of panicking.
	weird := &Object{keys: []string{"missing"}, vals: map[string]json.RawMessage{}}
	if out, err := weird.MarshalJSON(); err != nil || string(out) != `{"missing":null}` {
		t.Errorf("MarshalJSON with a dangling key = %q, %v", out, err)
	}
}

func TestProbeParserFallbacks(t *testing.T) {
	if got := ParseOsRelease(`NAME="Alpine"`); got != "Alpine" {
		t.Errorf("ParseOsRelease(NAME only) = %q", got)
	}

	if cpu, vcpus := ParseCpuInfo("processor : 0\nprocessor : 1\n"); vcpus != 2 || !strings.Contains(cpu, "Generic") {
		t.Errorf("ParseCpuInfo(generic) = %q, %d", cpu, vcpus)
	}
	if cpu, _ := ParseCpuInfo("processor : 0\nHardware : BCM2835\n"); !strings.Contains(cpu, "ARM64") {
		t.Errorf("ParseCpuInfo(ARM hardware) = %q", cpu)
	}

	if got := ParseMemInfo("Mem: 100"); got != 1 {
		t.Errorf("ParseMemInfo(free tiny) = %d, want 1", got)
	}
	if got := ParseMemInfo("SwapTotal: 1 kB"); got != 1 {
		t.Errorf("ParseMemInfo(no match) = %d, want 1", got)
	}

	// Empty board name falls back to the product name without repeating it;
	// empty BIOS version falls back to UEFI.
	raw := "Vendor\n---\n---\nProduct\n---\n---\n"
	board, bios := ParseDmiInfo(raw)
	if board != "Vendor Product" {
		t.Errorf("ParseDmiInfo board = %q, want Vendor Product", board)
	}
	if bios != "UEFI / SeaBIOS" {
		t.Errorf("ParseDmiInfo bios = %q", bios)
	}
	if _, bios := ParseDmiInfo("V\n---\nB\n---\nP\n---\nAMI\n---\n---\n2020-01-01"); !strings.Contains(bios, "AMI UEFI") {
		t.Errorf("ParseDmiInfo bios without version = %q", bios)
	}

	// Non-AMD CPU with IOMMU present reports VT-d.
	probed := ParseHardwareProbeOutput("===CPUINFO===\nmodel name\t: Intel(R) Xeon\n===IOMMU===\niommu_group\n")
	if probed.IOMMU != "Enabled (VT-d)" {
		t.Errorf("IOMMU = %q, want VT-d for an Intel CPU", probed.IOMMU)
	}

	if routes := ResolveConnectionRoute(NewObject()); routes.Primary != "localhost" || routes.Fallback != nil {
		t.Errorf("ResolveConnectionRoute(empty) = %+v", routes)
	}
}

func TestApplyProbeFillsMissingSpecs(t *testing.T) {
	updated := ApplyProbe(NewObject(), ProbedHardware{})
	specsRaw, ok := updated.Get("specs")
	if !ok {
		t.Fatal("ApplyProbe did not write specs")
	}
	specs, err := ParseObject(specsRaw)
	if err != nil {
		t.Fatalf("ParseObject(specs): %v", err)
	}
	for _, field := range []string{"cpu", "motherboard", "bios", "secureBoot", "iommu"} {
		if _, ok := specs.GetString(field); !ok {
			t.Errorf("specs.%s missing", field)
		}
	}
	// A probe that carries no IPMI/ECC evidence must not invent a DHCP
	// address or an ECC state.
	for _, field := range []string{"ipmi", "ecc"} {
		if _, ok := specs.Get(field); ok {
			t.Errorf("specs.%s must stay unknown when the probe has no evidence", field)
		}
	}
	if raw, _ := specs.Get("vcpus"); parsePositiveInt(raw) != 1 {
		t.Errorf("specs.vcpus = %s, want 1", raw)
	}
	if raw, _ := specs.Get("ramGiB"); parsePositiveInt(raw) != 1 {
		t.Errorf("specs.ramGiB = %s, want 1", raw)
	}
}
