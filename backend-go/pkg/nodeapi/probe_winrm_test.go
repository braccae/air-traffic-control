package nodeapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const windowsProbeSample = `{"osCaption":"Microsoft Windows Server 2022 Datacenter","osVersion":"10.0.20348","osBuild":"20348","osArch":"64-bit","cpu":"Intel(R) Xeon(R)  CPU E5-2670 0 @ 2.60GHz","vcpus":8,"ramBytes":17179869184,"boardVendor":"Dell Inc.","boardModel":"0XYZ","biosVendor":"Dell Inc.","biosVersion":"2.5.4","biosDate":"2020-01-01","secureBoot":"Enabled"}`

func TestWindowsProbeCommandIsReadOnly(t *testing.T) {
	script := WindowsProbeCommand()
	for _, want := range []string{
		"Get-CimInstance",
		"Win32_OperatingSystem",
		"Win32_ComputerSystem",
		"Win32_Processor",
		"Win32_BaseBoard",
		"Win32_BIOS",
		"Confirm-SecureBootUEFI",
		"ConvertTo-Json -Compress",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("probe script is missing %q", want)
		}
	}
	for _, forbidden := range []string{"Remove-", "Set-Item", "Restart-", "Stop-Computer", "Format-", "Invoke-Expression"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("probe script must stay read-only, found %q", forbidden)
		}
	}
}

func TestParseWindowsProbeOutputFull(t *testing.T) {
	hardware, err := ParseWindowsProbeOutput(windowsProbeSample)
	if err != nil {
		t.Fatalf("ParseWindowsProbeOutput: %v", err)
	}
	want := ProbedHardware{
		CPU:           "Intel(R) Xeon(R) CPU E5-2670 0 @ 2.60GHz",
		VCPUs:         8,
		RamGiB:        16,
		Motherboard:   "Dell Inc. 0XYZ",
		BIOS:          "Dell Inc. 2.5.4",
		OSDescription: "Microsoft Windows Server 2022 Datacenter (10.0.20348)",
		SecureBoot:    "Enabled",
		IOMMU:         "Unknown",
	}
	if !reflect.DeepEqual(hardware, want) {
		t.Fatalf("hardware = %+v, want %+v", hardware, want)
	}
}

func TestParseWindowsProbeOutputNumericStrings(t *testing.T) {
	hardware, err := ParseWindowsProbeOutput(`{"ramBytes":"8589934592","vcpus":"4"}`)
	if err != nil {
		t.Fatalf("ParseWindowsProbeOutput: %v", err)
	}
	if hardware.RamGiB != 8 || hardware.VCPUs != 4 {
		t.Fatalf("numeric strings = %+v, want RamGiB 8 and VCPUs 4", hardware)
	}
}

func TestParseWindowsProbeOutputToleratesNoise(t *testing.T) {
	raw := "WARNING: CIM query returned a partial result\r\n\r\n" + windowsProbeSample + "\r\n"
	hardware, err := ParseWindowsProbeOutput(raw)
	if err != nil {
		t.Fatalf("ParseWindowsProbeOutput: %v", err)
	}
	if hardware.VCPUs != 8 || hardware.SecureBoot != "Enabled" {
		t.Fatalf("noise-wrapped output = %+v", hardware)
	}
}

func TestParseWindowsProbeOutputEmptyObject(t *testing.T) {
	hardware, err := ParseWindowsProbeOutput("{}")
	if err != nil {
		t.Fatalf("ParseWindowsProbeOutput: %v", err)
	}
	// Every JSON-derived field is zero; IOMMU stays the honest constant so
	// ApplyProbe cannot write an invented "Disabled".
	want := ProbedHardware{IOMMU: "Unknown"}
	if !reflect.DeepEqual(hardware, want) {
		t.Fatalf("empty object = %+v, want %+v", hardware, want)
	}
}

func TestParseWindowsProbeOutputSecureBootPassthrough(t *testing.T) {
	for _, value := range []string{"Disabled", "Unknown"} {
		hardware, err := ParseWindowsProbeOutput(`{"secureBoot":"` + value + `"}`)
		if err != nil {
			t.Fatalf("ParseWindowsProbeOutput(%q): %v", value, err)
		}
		if hardware.SecureBoot != value {
			t.Errorf("secureBoot = %q, want %q", hardware.SecureBoot, value)
		}
	}
}

func TestParseWindowsProbeOutputInvalid(t *testing.T) {
	for _, raw := range []string{"", "not json", "{broken", "} {", "{oops}"} {
		if hardware, err := ParseWindowsProbeOutput(raw); err == nil {
			t.Errorf("ParseWindowsProbeOutput(%q) = %+v, want error", raw, hardware)
		}
	}
}

func TestParseWindowsProbeOutputIgnoresWrongTypes(t *testing.T) {
	hardware, err := ParseWindowsProbeOutput(`{"cpu":123,"vcpus":"eight","ramBytes":{"bytes":1},"boardVendor":null,"osCaption":"Only Caption"}`)
	if err != nil {
		t.Fatalf("ParseWindowsProbeOutput: %v", err)
	}
	want := ProbedHardware{OSDescription: "Only Caption", IOMMU: "Unknown"}
	if !reflect.DeepEqual(hardware, want) {
		t.Fatalf("wrong types = %+v, want %+v", hardware, want)
	}

	// A version without a caption has no honest description to build.
	hardware, err = ParseWindowsProbeOutput(`{"osVersion":"10.0"}`)
	if err != nil {
		t.Fatalf("ParseWindowsProbeOutput: %v", err)
	}
	if hardware.OSDescription != "" {
		t.Fatalf("osDescription = %q, want empty without a caption", hardware.OSDescription)
	}
}

func TestIsWindowsNode(t *testing.T) {
	byType := NewObject()
	byType.SetString("nodeType", "Windows Server")
	if !isWindowsNode(byType) {
		t.Error("a Windows node type must select the WinRM branch")
	}

	byProtocol := NewObject()
	byProtocol.SetString("connectionProtocol", "winrm")
	if !isWindowsNode(byProtocol) {
		t.Error("connectionProtocol winrm must select the WinRM branch")
	}

	byOverride := NewObject()
	byOverride.Set("pluginOverrides", json.RawMessage(`{"connection":"connection/winrm"}`))
	if !isWindowsNode(byOverride) {
		t.Error("a connection/winrm override must select the WinRM branch")
	}

	linux := NewObject()
	linux.SetString("nodeType", "linux")
	if isWindowsNode(linux) {
		t.Error("a linux node must stay on the SSH branch")
	}
	if isWindowsNode(nil) {
		t.Error("a nil node is not a Windows node")
	}
}
