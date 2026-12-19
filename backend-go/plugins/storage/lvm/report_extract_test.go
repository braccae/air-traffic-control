package lvm

import "testing"

func mustParseReport(t *testing.T, raw string) lvmReport {
	t.Helper()
	rep, msgs := parseLVMReport(raw)
	if len(msgs) != 0 {
		t.Fatalf("unexpected parse messages: %v", msgs)
	}
	return rep
}

// physicalVolumesFromReport must flatten every report section, skip rows
// without a device name, and sort the result by name.
func TestPhysicalVolumesFromReport(t *testing.T) {
	rep := mustParseReport(t, `{"report":[
	  {"pv":[
	    {"pv_name":"/dev/sdb1","vg_name":"vg_b","pv_size":"50.00g","pv_free":"20.00g"},
	    {"pv_name":"/dev/sda2","vg_name":"vg_a","pv_size":1024}
	  ]},
	  {"pv":[
	    {"pv_name":"/dev/sdc3"},
	    {"vg_name":"vg_ignored"}
	  ]}
	]}`)

	got := physicalVolumesFromReport(rep)
	if len(got) != 3 {
		t.Fatalf("expected 3 physical volumes, got %d (%+v)", len(got), got)
	}
	wantNames := []string{"/dev/sda2", "/dev/sdb1", "/dev/sdc3"}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Errorf("pv[%d].Name = %q, want %q (result must be sorted)", i, got[i].Name, want)
		}
	}
	if got[1].VG != "vg_b" || got[1].Size != "50.00g" || got[1].Free != "20.00g" {
		t.Errorf("unexpected pv row: %+v", got[1])
	}
	// Numeric LVM fields (bytes emitted unquoted) are stringified.
	if got[0].Size != "1024" {
		t.Errorf("expected numeric pv_size to become a string, got %q", got[0].Size)
	}
	if got[2].VG != "" || got[2].Size != "" {
		t.Errorf("expected empty optional fields for a bare pv row, got %+v", got[2])
	}
}

func TestVolumeGroupsFromReport(t *testing.T) {
	rep := mustParseReport(t, `{"report":[
	  {"vg":[
	    {"vg_name":"vg_b","pv_count":"2","lv_count":"1","vg_size":"100.00g","vg_free":"40.00g"},
	    {"vg_name":"vg_a","pv_count":3}
	  ]},
	  {"vg":[
	    {"vg_name":"vg_c"},
	    {"pv_count":"9"}
	  ]}
	]}`)

	got := volumeGroupsFromReport(rep)
	if len(got) != 3 {
		t.Fatalf("expected 3 volume groups, got %d (%+v)", len(got), got)
	}
	wantNames := []string{"vg_a", "vg_b", "vg_c"}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Errorf("vg[%d].Name = %q, want %q (result must be sorted)", i, got[i].Name, want)
		}
	}
	if got[1].PVCount != "2" || got[1].LVCount != "1" || got[1].Size != "100.00g" || got[1].Free != "40.00g" {
		t.Errorf("unexpected vg row: %+v", got[1])
	}
	if got[0].PVCount != "3" {
		t.Errorf("expected numeric pv_count to become a string, got %q", got[0].PVCount)
	}
}

func TestLogicalVolumesFromReport(t *testing.T) {
	rep := mustParseReport(t, `{"report":[
	  {"lv":[
	    {"lv_name":"lv_b","vg_name":"vg_data","lv_size":"20.00g","lv_attr":"-wi-ao----"},
	    {"lv_name":"lv_a","vg_name":"vg_data","lv_size":"10.00g"}
	  ]},
	  {"lv":[
	    {"lv_name":"lv_c"},
	    {"vg_name":"vg_data"}
	  ]}
	]}`)

	got := logicalVolumesFromReport(rep)
	if len(got) != 3 {
		t.Fatalf("expected 3 logical volumes, got %d (%+v)", len(got), got)
	}
	wantNames := []string{"lv_a", "lv_b", "lv_c"}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Errorf("lv[%d].Name = %q, want %q (result must be sorted)", i, got[i].Name, want)
		}
	}
	if got[1].VG != "vg_data" || got[1].Size != "20.00g" || got[1].Attr != "-wi-ao----" {
		t.Errorf("unexpected lv row: %+v", got[1])
	}
}
