package smart

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func readResult(t *testing.T, output string) map[string]any {
	t.Helper()
	r := stubRunner{run: func(_ context.Context, _ string) (string, error) {
		return output, nil
	}}
	data, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("Read returned %T, want map[string]any", data)
	}
	return m
}

func disksOf(t *testing.T, m map[string]any) []map[string]any {
	t.Helper()
	disks, ok := m["disks"].([]map[string]any)
	if !ok {
		t.Fatalf("disks = %T, want []map[string]any", m["disks"])
	}
	return disks
}

func TestRead_NilRunner(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, plugin.HostFacts{}); err == nil {
		t.Fatal("expected an error for a nil runner")
	}
}

func TestRead_RunnerError(t *testing.T) {
	wantErr := errors.New("ssh: connection refused")
	r := stubRunner{run: func(_ context.Context, _ string) (string, error) {
		return "", wantErr
	}}
	if _, err := New().Read(context.Background(), r, plugin.HostFacts{}); !errors.Is(err, wantErr) {
		t.Fatalf("Read error = %v, want %v", err, wantErr)
	}
}

func TestRead_FullLsblkAndSMARTOutput(t *testing.T) {
	output := `{"blockdevices":[
		{"name":"sda","path":"/dev/sda","model":"  WDC WD40  ","size":2199023255552,"type":"disk","tran":"sata","fstype":"ext4","mountpoint":"/mnt/data","mountpoints":["/mnt/data",""],"rota":true,
		 "children":[{"name":"sda1","size":536870912,"type":"part","fstype":"vfat","mountpoint":"/boot/efi","mountpoints":["/boot/efi",""]}]},
		{"name":"nvme0n1","size":1073741824,"type":"disk","rota":1,"mountpoints":["","/var/lib"]},
		{"name":"loop0","size":"not-a-number","type":"loop","rota":false,
		 "children":[{"name":"loop0p1","size":1048576,"type":"part","mountpoints":["",""]}]}
	]}
===SMART===
/dev/sda -d scsi # /dev/sda, SCSI device`

	m := readResult(t, output)
	if m["smartAvailable"] != true {
		t.Errorf("smartAvailable = %v, want true", m["smartAvailable"])
	}
	if _, ok := m["smartWarning"]; ok {
		t.Errorf("unexpected smartWarning with smartctl present: %v", m["smartWarning"])
	}
	disks := disksOf(t, m)
	if len(disks) != 3 {
		t.Fatalf("got %d disks, want 3: %+v", len(disks), disks)
	}

	sda := disks[0]
	if sda["name"] != "sda" || sda["size"] != "2.0 TB" || sda["model"] != "WDC WD40" {
		t.Errorf("unexpected sda entry: %+v", sda)
	}
	if sda["mountpoint"] != "/mnt/data" || sda["tran"] != "sata" || sda["rota"] != true {
		t.Errorf("unexpected sda mount/tran/rota: %+v", sda)
	}
	// The stub returns the lsblk/scan output for every command, so the
	// per-device smartctl -H query yields no parseable health verdict.
	if sda["smartStatus"] != "UNKNOWN" {
		t.Errorf("sda smartStatus = %v, want UNKNOWN", sda["smartStatus"])
	}
	children, ok := sda["children"].([]map[string]any)
	if !ok || len(children) != 1 {
		t.Fatalf("sda children = %#v, want one child", sda["children"])
	}
	if children[0]["mountpoint"] != "/boot/efi" || children[0]["size"] != "512.0 MB" {
		t.Errorf("unexpected sda child: %+v", children[0])
	}

	nvme := disks[1]
	if nvme["tran"] != "nvme" {
		t.Errorf("nvme tran = %v, want nvme fallback from device name", nvme["tran"])
	}
	if nvme["mountpoint"] != "/var/lib" || nvme["rota"] != true || nvme["size"] != "1.0 GB" {
		t.Errorf("unexpected nvme entry: %+v", nvme)
	}

	loop := disks[2]
	if loop["size"] != "0 B" {
		t.Errorf("loop size = %v, want 0 B for an unparseable size", loop["size"])
	}
	loopChildren, ok := loop["children"].([]map[string]any)
	if !ok || len(loopChildren) != 1 {
		t.Fatalf("loop children = %#v, want one child", loop["children"])
	}
	if loopChildren[0]["mountpoint"] != "" {
		t.Errorf("loop child mountpoint = %v, want empty fallback", loopChildren[0]["mountpoint"])
	}
}

func TestRead_NoSMARTTool(t *testing.T) {
	cases := []struct {
		name   string
		output string
	}{
		{"no smart section", `{"blockdevices":[{"name":"sda","size":1024,"type":"disk","mountpoint":"/"}]}`},
		{"NO_SMART marker", "{\"blockdevices\":[]}\n===SMART===\nNO_SMART"},
		{"empty smart section", "{\"blockdevices\":[]}\n===SMART===\n   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := readResult(t, tc.output)
			if m["smartAvailable"] != false {
				t.Errorf("smartAvailable = %v, want false", m["smartAvailable"])
			}
			warning, _ := m["smartWarning"].(string)
			if warning == "" {
				t.Error("expected a smartWarning when smartctl is missing")
			}
			for _, d := range disksOf(t, m) {
				if d["smartStatus"] != "Kernel sysfs: Live" {
					t.Errorf("smartStatus = %v, want kernel sysfs fallback", d["smartStatus"])
				}
			}
		})
	}
}

func TestRead_MalformedLsblkJSON(t *testing.T) {
	m := readResult(t, "this is not json\n===SMART===\n/dev/sda -d scsi")
	if got := disksOf(t, m); len(got) != 0 {
		t.Errorf("got %d disks from malformed JSON, want 0", len(got))
	}
}

func TestRead_MountpointFallbacks(t *testing.T) {
	output := `{"blockdevices":[
		{"name":"sdb","size":1048576,"type":"disk","mountpoint":"/srv","mountpoints":["",""]},
		{"name":"sdc","size":1048576,"type":"disk","mountpoint":"/opt"}
	]}`
	disks := disksOf(t, readResult(t, output))
	if len(disks) != 2 {
		t.Fatalf("got %d disks, want 2", len(disks))
	}
	if disks[0]["mountpoint"] != "/srv" {
		t.Errorf("mountpoint = %v, want fallback to /srv when all mountpoints are empty", disks[0]["mountpoint"])
	}
	if disks[1]["mountpoint"] != "/opt" {
		t.Errorf("mountpoint = %v, want /opt when mountpoints is absent", disks[1]["mountpoint"])
	}
}
