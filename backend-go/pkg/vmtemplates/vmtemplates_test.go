package vmtemplates

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"gopkg.in/yaml.v3"
)

const (
	testKey1 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFo3cxgSbLk0uV/Gn7HDZumzjH8RXlnf3O5Fif23FWAE"
	testKey2 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILhX/hgENbSIT0ZkaWfQUHilE/L+XBdGMoC64Jz2MUOO"
)

func want(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}
func wantNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
func wantErrIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}
func sampleInput(name string) TemplateInput {
	return TemplateInput{
		Name: name, OSFamily: "ubuntu", Hypervisor: "libvirt",
		ImageRef: "/var/lib/libvirt/images/ubuntu-24.04.qcow2", SHA256: strings.Repeat("a", 64),
		DefaultVCPUs: 2, DefaultRAMMiB: 4096, DefaultDiskGiB: 40, DefaultUser: "ubuntu",
		Tags: []string{"base", "ubuntu"},
	}
}
func sampleCloudInit(hostname string) CloudInitRequest {
	return CloudInitRequest{Hostname: hostname, Username: "ubuntu", SSHAuthorizedKeys: []string{testKey1}, Network: CloudInitNetwork{Mode: "dhcp"}}
}
func memoryStore(t *testing.T, now func() time.Time) *Store {
	t.Helper()
	s, err := OpenStore(":memory:", StoreOptions{Now: now})
	wantNoErr(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func repeatStrings(v string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = v
	}
	return out
}
func yamlUnmarshal(raw string, dst any) error { return yaml.Unmarshal([]byte(raw), dst) }
func anyStrings(v any) []string {
	switch arr := v.(type) {
	case []string:
		return arr
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
func argvOf(t *testing.T, step plugin.TaskStep) []string {
	t.Helper()
	raw, ok := step.Params["argv"]
	want(t, ok, "command step missing argv: %#v", step.Params)
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			want(t, ok, "argv item type = %T", item)
			out = append(out, s)
		}
		return out
	default:
		t.Fatalf("argv type = %T", raw)
		return nil
	}
}
func assertNoShell(t *testing.T, spec plugin.TaskSpec) {
	t.Helper()
	raw, err := json.Marshal(spec)
	wantNoErr(t, err)
	text := string(raw)
	for _, bad := range []string{"ansible.builtin.shell", "sh -c", `"cmd"`} {
		want(t, !strings.Contains(text, bad), "compiled spec contains forbidden %q: %s", bad, text)
	}
	for _, step := range spec.Steps {
		if step.Module == "ansible.builtin.command" {
			_, hasCmd := step.Params["cmd"]
			want(t, !hasCmd, "command step must use argv, not cmd: %#v", step.Params)
		}
	}
}

func TestOpenStore(t *testing.T) {
	_, err := OpenStore("   ", StoreOptions{})
	wantErrIs(t, err, ErrValidation)
	blocker := filepath.Join(t.TempDir(), "blocker")
	wantNoErr(t, os.WriteFile(blocker, []byte("x"), 0o600))
	_, err = OpenStore(filepath.Join(blocker, "db.sqlite"), StoreOptions{})
	want(t, err != nil, "expected mkdir/open error under a file")
	_, err = OpenStore(filepath.Join(t.TempDir(), "bad\x00name.sqlite"), StoreOptions{})
	want(t, err != nil, "expected NUL path error")

	mem := memoryStore(t, nil)
	want(t, mem.now != nil, "default clock must be installed")
	items, err := mem.List(context.Background())
	wantNoErr(t, err)
	want(t, items != nil && len(items) == 0, "empty list must be non-nil: %#v", items)
	wantNoErr(t, mem.Close())

	path := filepath.Join(t.TempDir(), "templates", "vms.sqlite")
	fixed := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	s, err := OpenStore(path, StoreOptions{Now: func() time.Time { return fixed }})
	wantNoErr(t, err)
	tmpl, err := s.Create(context.Background(), sampleInput("persisted"))
	wantNoErr(t, err)
	want(t, tmpl.CreatedAt.Equal(fixed) && tmpl.UpdatedAt.Equal(fixed), "injected clock not used: %+v", tmpl)
	wantNoErr(t, s.Close())
	info, err := os.Stat(path)
	wantNoErr(t, err)
	if runtime.GOOS != "windows" {
		want(t, info.Mode().Perm() == 0o600, "mode = %o, want 0600", info.Mode().Perm())
	}
	reopened, err := OpenStore(path, StoreOptions{})
	wantNoErr(t, err)
	got, err := reopened.Get(context.Background(), tmpl.ID)
	wantNoErr(t, err)
	want(t, got.Name == "persisted" && got.DefaultUser == "ubuntu", "unexpected persisted template: %+v", got)
	wantNoErr(t, reopened.Close())
}

func TestValidateTemplateInput(t *testing.T) {
	in := sampleInput("  Ubuntu 24  ")
	in.OSFamily = " Ubuntu "
	in.Hypervisor = " LIBVIRT "
	in.ImageRef = "  /images/base.qcow2  "
	in.SHA256 = strings.ToUpper(strings.Repeat("ab", 32))
	in.DefaultUser = " ubuntu "
	in.Tags = []string{"  base ", "", "prod"}
	norm, err := ValidateTemplateInput(in)
	wantNoErr(t, err)
	want(t, norm.Name == "Ubuntu 24", "name = %q", norm.Name)
	want(t, norm.OSFamily == "Ubuntu", "osFamily = %q", norm.OSFamily)
	want(t, norm.Hypervisor == "libvirt", "hypervisor = %q", norm.Hypervisor)
	want(t, norm.ImageRef == "/images/base.qcow2", "imageRef = %q", norm.ImageRef)
	want(t, norm.SHA256 == strings.Repeat("ab", 32), "sha256 = %q", norm.SHA256)
	want(t, norm.DefaultUser == "ubuntu", "defaultUser = %q", norm.DefaultUser)
	want(t, slices.Equal(norm.Tags, []string{"base", "prod"}), "tags = %#v", norm.Tags)

	sentinel := "ZZSECRET99"
	cases := []struct {
		name string
		mut  func(*TemplateInput)
	}{
		{"empty name", func(v *TemplateInput) { v.Name = "   " }},
		{"control name", func(v *TemplateInput) { v.Name = sentinel + "\x01" }},
		{"long name", func(v *TemplateInput) { v.Name = strings.Repeat("a", 129) }},
		{"bad osFamily", func(v *TemplateInput) { v.OSFamily = sentinel + "!" }},
		{"bad hypervisor", func(v *TemplateInput) { v.Hypervisor = sentinel }},
		{"empty image", func(v *TemplateInput) { v.ImageRef = " " }},
		{"dash image", func(v *TemplateInput) { v.ImageRef = "-" + sentinel }},
		{"shell image", func(v *TemplateInput) { v.ImageRef = sentinel + ";rm -rf /" }},
		{"long image", func(v *TemplateInput) { v.ImageRef = strings.Repeat("a", 513) }},
		{"short sha", func(v *TemplateInput) { v.SHA256 = sentinel }},
		{"nonhex sha", func(v *TemplateInput) { v.SHA256 = strings.Repeat("z", 64) }},
		{"vcpus low", func(v *TemplateInput) { v.DefaultVCPUs = 0 }},
		{"vcpus high", func(v *TemplateInput) { v.DefaultVCPUs = 129 }},
		{"ram low", func(v *TemplateInput) { v.DefaultRAMMiB = 255 }},
		{"ram high", func(v *TemplateInput) { v.DefaultRAMMiB = 1048577 }},
		{"disk low", func(v *TemplateInput) { v.DefaultDiskGiB = 0 }},
		{"disk high", func(v *TemplateInput) { v.DefaultDiskGiB = 16385 }},
		{"bad user", func(v *TemplateInput) { v.DefaultUser = sentinel }},
		{"user leading digit", func(v *TemplateInput) { v.DefaultUser = "1ubuntu" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := sampleInput("ok")
			tc.mut(&v)
			_, err := ValidateTemplateInput(v)
			wantErrIs(t, err, ErrValidation)
			want(t, !strings.Contains(err.Error(), sentinel), "validation error echoed input: %q", err.Error())
		})
	}
}

func TestStoreCRUD(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	s := memoryStore(t, func() time.Time { return now })
	ctx := context.Background()

	zeta, err := s.Create(ctx, sampleInput("zeta"))
	wantNoErr(t, err)
	want(t, strings.HasPrefix(zeta.ID, "vmt_") && len(zeta.ID) > 8, "bad id: %q", zeta.ID)
	mid, err := s.Create(ctx, sampleInput("Middle"))
	wantNoErr(t, err)
	alpha, err := s.Create(ctx, sampleInput("alpha"))
	wantNoErr(t, err)

	_, err = s.Create(ctx, sampleInput("ALPHA"))
	wantErrIs(t, err, ErrConflict)

	items, err := s.List(ctx)
	wantNoErr(t, err)
	want(t, len(items) == 3, "list len = %d", len(items))
	want(t, items[0].Name == "alpha" && items[1].Name == "Middle" && items[2].Name == "zeta", "sort order = %q, %q, %q", items[0].Name, items[1].Name, items[2].Name)

	got, err := s.Get(ctx, alpha.ID)
	wantNoErr(t, err)
	want(t, got.Name == "alpha" && got.DefaultVCPUs == 2, "get = %+v", got)
	_, err = s.Get(ctx, "missing")
	wantErrIs(t, err, ErrNotFound)
	_, err = s.Get(ctx, "  ")
	wantErrIs(t, err, ErrNotFound)

	now = now.Add(time.Hour)
	upd := sampleInput("alpha-renamed")
	upd.Hypervisor = "proxmox"
	upd.DefaultVCPUs = 8
	updated, err := s.Update(ctx, alpha.ID, upd)
	wantNoErr(t, err)
	want(t, updated.ID == alpha.ID && updated.CreatedAt.Equal(alpha.CreatedAt), "update did not preserve id/createdAt: %+v", updated)
	want(t, updated.UpdatedAt.Equal(now) && updated.Name == "alpha-renamed" && updated.Hypervisor == "proxmox", "updated = %+v", updated)
	_, err = s.Update(ctx, "missing", sampleInput("x"))
	wantErrIs(t, err, ErrNotFound)
	_, err = s.Update(ctx, mid.ID, sampleInput("ZETA"))
	wantErrIs(t, err, ErrConflict)
	_, err = s.Update(ctx, mid.ID, TemplateInput{Name: "bad"})
	wantErrIs(t, err, ErrValidation)

	wantNoErr(t, s.Delete(ctx, mid.ID))
	_, err = s.Get(ctx, mid.ID)
	wantErrIs(t, err, ErrNotFound)
	wantErrIs(t, s.Delete(ctx, mid.ID), ErrNotFound)
	wantErrIs(t, s.Delete(ctx, ""), ErrNotFound)

	want(t, zeta.ID != alpha.ID && zeta.ID != mid.ID, "ids must be unique")
	_, err = s.db.ExecContext(ctx, `UPDATE vm_templates SET tags='not-json' WHERE id=?`, zeta.ID)
	wantNoErr(t, err)
	_, err = s.Get(ctx, zeta.ID)
	want(t, err != nil && !errors.Is(err, ErrValidation), "corrupt tags should surface scan error: %v", err)
}

func TestStoreClosedDatabaseErrors(t *testing.T) {
	s, err := OpenStore(":memory:", StoreOptions{})
	wantNoErr(t, err)
	wantNoErr(t, s.Close())
	ctx := context.Background()
	_, err = s.Create(ctx, sampleInput("closed"))
	want(t, err != nil, "create on closed DB must fail")
	_, err = s.Get(ctx, "missing")
	want(t, err != nil, "get on closed DB must fail")
	_, err = s.List(ctx)
	want(t, err != nil, "list on closed DB must fail")
	_, err = s.Update(ctx, "missing", sampleInput("closed"))
	want(t, err != nil, "update on closed DB must fail")
	want(t, s.Delete(ctx, "missing") != nil, "delete on closed DB must fail")
}

func TestCloudInitDHCPAndStatic(t *testing.T) {
	req := sampleCloudInit("web-01")
	req.SSHAuthorizedKeys = []string{testKey1 + " ops@example"}
	req.Packages = []string{"curl", "vim"}
	ci, err := RenderCloudInit(req)
	wantNoErr(t, err)
	want(t, strings.HasPrefix(ci.UserData, "#cloud-config\n"), "userData header = %q", ci.UserData)
	var userDoc map[string]any
	wantNoErr(t, yamlUnmarshal(ci.UserData[len("#cloud-config\n"):], &userDoc))
	want(t, userDoc["hostname"] == "web-01", "hostname = %v", userDoc["hostname"])
	want(t, userDoc["package_update"] == true, "package_update = %v", userDoc["package_update"])
	want(t, slices.Contains(anyStrings(userDoc["packages"]), "curl"), "packages = %#v", userDoc["packages"])
	users := userDoc["users"].([]any)
	u := users[0].(map[string]any)
	want(t, u["name"] == "ubuntu", "user = %#v", u)
	want(t, slices.Equal(anyStrings(u["ssh_authorized_keys"]), []string{testKey1}), "keys = %#v", u["ssh_authorized_keys"])

	var netDoc map[string]any
	wantNoErr(t, yamlUnmarshal(ci.NetworkConfig, &netDoc))
	want(t, netDoc["version"] == 2, "version = %v", netDoc["version"])
	eth0 := netDoc["ethernets"].(map[string]any)["eth0"].(map[string]any)
	want(t, eth0["dhcp4"] == true, "eth0 = %#v", eth0)

	noPkgs, err := RenderCloudInit(sampleCloudInit("nodeps"))
	wantNoErr(t, err)
	want(t, strings.Contains(noPkgs.UserData, "packages: []"), "empty packages output = %q", noPkgs.UserData)
	want(t, strings.Contains(noPkgs.UserData, "package_update: false"), "empty package_update output = %q", noPkgs.UserData)

	static := sampleCloudInit("static-01")
	static.Network = CloudInitNetwork{Mode: " STATIC ", CIDR: "192.168.10.50/24", Gateway: "192.168.10.1", DNS: []string{"1.1.1.1", "8.8.8.8"}}
	ci, err = RenderCloudInit(static)
	wantNoErr(t, err)
	var staticDoc map[string]any
	wantNoErr(t, yamlUnmarshal(ci.NetworkConfig, &staticDoc))
	want(t, staticDoc["version"] == 2, "version = %v", staticDoc["version"])
	eth := staticDoc["ethernets"].(map[string]any)["eth0"].(map[string]any)
	want(t, slices.Equal(anyStrings(eth["addresses"]), []string{"192.168.10.50/24"}), "addresses = %#v", eth["addresses"])
	routes := eth["routes"].([]any)
	route := routes[0].(map[string]any)
	want(t, route["to"] == "default" && route["via"] == "192.168.10.1", "route = %#v", route)
	ns := eth["nameservers"].(map[string]any)
	want(t, slices.Equal(anyStrings(ns["addresses"]), []string{"1.1.1.1", "8.8.8.8"}), "dns = %#v", ns["addresses"])

	both := sampleCloudInit("two-keys")
	both.SSHAuthorizedKeys = []string{testKey1, testKey2}
	ci, err = RenderCloudInit(both)
	wantNoErr(t, err)
	want(t, strings.Contains(ci.UserData, testKey1) && strings.Contains(ci.UserData, testKey2), "both keys missing")
}

func TestCloudInitValidation(t *testing.T) {
	sentinel := "ZZSECRET77"
	base := func() CloudInitRequest { return sampleCloudInit("web-01") }
	cases := []struct {
		name string
		mut  func(*CloudInitRequest)
	}{
		{"empty hostname", func(r *CloudInitRequest) { r.Hostname = " " }},
		{"upper hostname", func(r *CloudInitRequest) { r.Hostname = sentinel }},
		{"underscore hostname", func(r *CloudInitRequest) { r.Hostname = "bad_host" }},
		{"long hostname", func(r *CloudInitRequest) { r.Hostname = strings.Repeat("a", 64) }},
		{"empty username", func(r *CloudInitRequest) { r.Username = "" }},
		{"upper username", func(r *CloudInitRequest) { r.Username = sentinel }},
		{"digit username", func(r *CloudInitRequest) { r.Username = "1user" }},
		{"long username", func(r *CloudInitRequest) { r.Username = strings.Repeat("a", 33) }},
		{"no keys", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = nil }},
		{"too many keys", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = repeatStrings(testKey1, 33) }},
		{"empty key", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = []string{""} }},
		{"newline key", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = []string{testKey1 + "\n"} }},
		{"space key", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = []string{" " + testKey1} }},
		{"bad key", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = []string{sentinel} }},
		{"option key", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = []string{`command="id" ` + testKey1} }},
		{"two keys line", func(r *CloudInitRequest) { r.SSHAuthorizedKeys = []string{testKey1 + " " + testKey2} }},
		{"empty package", func(r *CloudInitRequest) { r.Packages = []string{""} }},
		{"bad package", func(r *CloudInitRequest) { r.Packages = []string{sentinel} }},
		{"dash package", func(r *CloudInitRequest) { r.Packages = []string{"-curl"} }},
		{"space package", func(r *CloudInitRequest) { r.Packages = []string{"curl vim"} }},
		{"bad mode", func(r *CloudInitRequest) { r.Network.Mode = sentinel }},
		{"dhcp cidr", func(r *CloudInitRequest) { r.Network.CIDR = "192.168.1.10/24" }},
		{"dhcp gateway", func(r *CloudInitRequest) { r.Network.Gateway = "192.168.1.1" }},
		{"dhcp dns", func(r *CloudInitRequest) { r.Network.DNS = []string{"1.1.1.1"} }},
		{"static no cidr", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", Gateway: "192.168.1.1", DNS: []string{"1.1.1.1"}}
		}},
		{"static ipv6 cidr", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "fd00::1/64", Gateway: "192.168.1.1", DNS: []string{"1.1.1.1"}}
		}},
		{"static bad cidr", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: sentinel, Gateway: "192.168.1.1", DNS: []string{"1.1.1.1"}}
		}},
		{"static zero cidr", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "0.0.0.0/24", Gateway: "192.168.1.1", DNS: []string{"1.1.1.1"}}
		}},
		{"static bad gateway", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: sentinel, DNS: []string{"1.1.1.1"}}
		}},
		{"static gateway outside", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: "10.0.0.1", DNS: []string{"1.1.1.1"}}
		}},
		{"static gateway equals host", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: "192.168.1.50", DNS: []string{"1.1.1.1"}}
		}},
		{"static no dns", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: "192.168.1.1"}
		}},
		{"static too many dns", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: "192.168.1.1", DNS: repeatStrings("1.1.1.1", 9)}
		}},
		{"static bad dns", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: "192.168.1.1", DNS: []string{sentinel}}
		}},
		{"static ipv6 dns", func(r *CloudInitRequest) {
			r.Network = CloudInitNetwork{Mode: "static", CIDR: "192.168.1.50/24", Gateway: "192.168.1.1", DNS: []string{"::1"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := base()
			tc.mut(&r)
			_, err := RenderCloudInit(r)
			wantErrIs(t, err, ErrValidation)
			want(t, !strings.Contains(err.Error(), sentinel), "validation error echoed input: %q", err.Error())
		})
	}
}

func proxmoxTemplate(name string) Template {
	t := sampleInput(name)
	t.Hypervisor = "proxmox"
	return t
}
func TestCompileProvisionLibvirt(t *testing.T) {
	tmpl := sampleInput("ubuntu-base")
	req := ProvisionRequest{VMName: "web-01", CloudInit: sampleCloudInit("web-01")}
	req.CloudInit.Username = ""
	spec, err := CompileProvision(tmpl, req)
	wantNoErr(t, err)
	want(t, spec.Name == "Provision libvirt VM web-01 from template ubuntu-base", "name = %q", spec.Name)
	want(t, len(spec.Steps) == 4, "steps = %d", len(spec.Steps))
	dir := "/var/lib/libvirt/cloud-init/web-01"
	want(t, spec.Steps[0].Module == "ansible.builtin.file" && spec.Steps[0].Params["path"] == dir && spec.Steps[0].Params["state"] == "directory" && spec.Steps[0].Params["mode"] == "0700", "file step = %#v", spec.Steps[0])
	want(t, spec.Steps[1].Module == "ansible.builtin.copy" && spec.Steps[1].Params["dest"] == dir+"/user-data" && spec.Steps[1].Params["mode"] == "0600", "user-data copy = %#v", spec.Steps[1])
	want(t, spec.Steps[2].Module == "ansible.builtin.copy" && spec.Steps[2].Params["dest"] == dir+"/network-config" && spec.Steps[2].Params["mode"] == "0600", "network-config copy = %#v", spec.Steps[2])
	userData, _ := spec.Steps[1].Params["content"].(string)
	networkConfig, _ := spec.Steps[2].Params["content"].(string)
	want(t, strings.HasPrefix(userData, "#cloud-config\n") && strings.Contains(userData, "web-01") && strings.Contains(userData, "ubuntu") && strings.Contains(userData, testKey1), "userData = %q", userData)
	want(t, strings.Contains(networkConfig, "version: 2") && strings.Contains(networkConfig, "dhcp4: true"), "networkConfig = %q", networkConfig)
	argv := argvOf(t, spec.Steps[3])
	expectedArgv := []string{
		"virt-install", "--connect", "qemu:///system", "--name", "web-01",
		"--memory", "4096", "--vcpus", "2",
		"--disk", "path=/var/lib/libvirt/images/ubuntu-24.04.qcow2,format=qcow2,size=40",
		"--cloud-init", "user-data=" + dir + "/user-data,network-config=" + dir + "/network-config",
		"--import", "--noautoconsole",
	}
	want(t, slices.Equal(argv, expectedArgv), "argv = %#v\nwant %#v", argv, expectedArgv)
	assertNoShell(t, spec)

	over := ProvisionRequest{
		VMName: "db-02", VCPUs: 4, RAMMiB: 8192, DiskGiB: 80,
		CloudInit: CloudInitRequest{
			Hostname: "db-02", Username: "alice", SSHAuthorizedKeys: []string{testKey1, testKey2},
			Packages: []string{"postgresql"}, Network: CloudInitNetwork{Mode: "static", CIDR: "10.0.0.20/24", Gateway: "10.0.0.1", DNS: []string{"10.0.0.2"}},
		},
	}
	spec, err = CompileProvision(tmpl, over)
	wantNoErr(t, err)
	argv = argvOf(t, spec.Steps[3])
	want(t, slices.Contains(argv, "8192") && slices.Contains(argv, "4") && strings.Contains(strings.Join(argv, " "), "size=80"), "override argv = %#v", argv)
	content, _ := spec.Steps[1].Params["content"].(string)
	want(t, strings.Contains(content, "alice") && strings.Contains(content, "postgresql"), "override user-data = %q", content)
	assertNoShell(t, spec)
}

func TestCompileProvisionProxmox(t *testing.T) {
	tmpl := proxmoxTemplate("pve-ubuntu")
	req := ProvisionRequest{VMName: "db-01", VMID: 201, TemplateVMID: 9000}
	spec, err := CompileProvision(tmpl, req)
	wantNoErr(t, err)
	want(t, len(spec.Steps) == 2, "steps = %d", len(spec.Steps))
	want(t, slices.Equal(argvOf(t, spec.Steps[0]), []string{"qm", "clone", "9000", "201", "--name", "db-01", "--full"}), "clone argv = %#v", argvOf(t, spec.Steps[0]))
	want(t, slices.Equal(argvOf(t, spec.Steps[1]), []string{"qm", "set", "201", "--cores", "2", "--memory", "4096", "--ciuser", "ubuntu"}), "set argv = %#v", argvOf(t, spec.Steps[1]))
	assertNoShell(t, spec)

	req.VCPUs, req.RAMMiB = 4, 8192
	spec, err = CompileProvision(tmpl, req)
	wantNoErr(t, err)
	want(t, slices.Equal(argvOf(t, spec.Steps[1]), []string{"qm", "set", "201", "--cores", "4", "--memory", "8192", "--ciuser", "ubuntu"}), "override set argv = %#v", argvOf(t, spec.Steps[1]))

	bad := []ProvisionRequest{
		{VMName: "db-01", VMID: 99, TemplateVMID: 9000},
		{VMName: "db-01", VMID: 1000000000, TemplateVMID: 9000},
		{VMName: "db-01", VMID: 0, TemplateVMID: 9000},
		{VMName: "db-01", VMID: 201, TemplateVMID: 99},
		{VMName: "db-01", VMID: 201, TemplateVMID: 1000000000},
		{VMName: "db-01", VMID: 201, TemplateVMID: 201},
	}
	for _, r := range bad {
		_, err := CompileProvision(tmpl, r)
		wantErrIs(t, err, ErrValidation)
	}
}

func TestCompileProvisionValidation(t *testing.T) {
	tmpl := sampleInput("valid")
	sentinel := "ZZSECRET55"
	badTemplates := []Template{
		func() Template { v := sampleInput("x"); v.ImageRef = "-" + sentinel; return v }(),
		func() Template { v := sampleInput("x"); v.Hypervisor = sentinel; return v }(),
		func() Template { v := sampleInput("x"); v.DefaultVCPUs = 0; return v }(),
	}
	for _, bt := range badTemplates {
		_, err := CompileProvision(bt, ProvisionRequest{VMName: "ok", CloudInit: sampleCloudInit("ok")})
		wantErrIs(t, err, ErrValidation)
		want(t, !strings.Contains(err.Error(), sentinel), "template error echoed input: %q", err.Error())
	}
	badNames := []string{"", " ", sentinel, "BadName", "bad/name", strings.Repeat("a", 64)}
	for _, name := range badNames {
		_, err := CompileProvision(tmpl, ProvisionRequest{VMName: name, CloudInit: sampleCloudInit("ok")})
		wantErrIs(t, err, ErrValidation)
		want(t, !strings.Contains(err.Error(), sentinel), "vmName error echoed input: %q", err.Error())
	}
	badRes := []ProvisionRequest{
		{VMName: "ok", VCPUs: -1, CloudInit: sampleCloudInit("ok")},
		{VMName: "ok", VCPUs: 129, CloudInit: sampleCloudInit("ok")},
		{VMName: "ok", RAMMiB: 255, CloudInit: sampleCloudInit("ok")},
		{VMName: "ok", RAMMiB: 1048577, CloudInit: sampleCloudInit("ok")},
		{VMName: "ok", DiskGiB: -1, CloudInit: sampleCloudInit("ok")},
		{VMName: "ok", DiskGiB: 16385, CloudInit: sampleCloudInit("ok")},
	}
	for _, r := range badRes {
		_, err := CompileProvision(tmpl, r)
		wantErrIs(t, err, ErrValidation)
	}
	badCI := sampleCloudInit(sentinel)
	_, err := CompileProvision(tmpl, ProvisionRequest{VMName: "ok", CloudInit: badCI})
	wantErrIs(t, err, ErrValidation)
	want(t, !strings.Contains(err.Error(), sentinel), "cloud-init error echoed input: %q", err.Error())

	wantNoErr(t, validateCloudInitArtifacts("#cloud-config\nhostname: x\n", "version: 2\n"))
	wantErrIs(t, validateCloudInitArtifacts("hostname: x\n", "version: 2\n"), ErrValidation)
	wantErrIs(t, validateCloudInitArtifacts("#cloud-config\n\x00", "version: 2"), ErrValidation)
	wantErrIs(t, validateCloudInitArtifacts("#cloud-config\n", "  "), ErrValidation)
	wantErrIs(t, validateCloudInitArtifacts("#cloud-config\n", "version: 2\x00"), ErrValidation)
}

func newTestAPI(t *testing.T) (*Store, *http.ServeMux) {
	t.Helper()
	fixed := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	s := memoryStore(t, func() time.Time { return fixed })
	mux := http.NewServeMux()
	NewAPI(s).Register(mux)
	return s, mux
}
func doReq(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, r))
	return rec
}
func decodeResp(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
}
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	wantNoErr(t, err)
	return string(raw)
}

func TestAPIFailClosedAndRouting(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(nil).Register(mux)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := doReq(mux, method, "/api/vm-templates", "{}")
		want(t, rec.Code == http.StatusServiceUnavailable, "nil store %s = %d, body=%s", method, rec.Code, rec.Body.String())
		want(t, strings.Contains(rec.Body.String(), "store unavailable"), "nil store body = %s", rec.Body.String())
	}
	nilMux := http.NewServeMux()
	var nilAPI *API
	nilAPI.Register(nilMux)
	rec := doReq(nilMux, http.MethodGet, "/api/vm-templates", "")
	want(t, rec.Code == http.StatusServiceUnavailable, "nil API = %d", rec.Code)

	_, mux = newTestAPI(t)
	_ = doReq(mux, http.MethodPost, "/api/vm-templates", mustJSON(t, sampleInput("method-template")))
	rec = doReq(mux, http.MethodGet, "/api/vm-templates", "")
	var list struct {
		Templates []Template `json:"templates"`
		Count     int        `json:"count"`
	}
	decodeResp(t, rec, &list)
	id := list.Templates[0].ID
	methodCases := []struct {
		method, path string
		want         int
	}{
		{http.MethodPatch, "/api/vm-templates", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/vm-templates/" + id, http.StatusMethodNotAllowed},
		{http.MethodPut, "/api/vm-templates/" + id, http.StatusOK},
		{http.MethodGet, "/api/vm-templates/" + id + "/render-cloudinit", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/vm-templates/" + id + "/compile-provision", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/vm-templates/", http.StatusNotFound},
		{http.MethodGet, "/api/vm-templates/" + id + "/unknown", http.StatusNotFound},
		{http.MethodPost, "/api/vm-templates/" + id + "/unknown", http.StatusNotFound},
		{http.MethodGet, "/api/vm-templates/" + id + "/a/b", http.StatusNotFound},
	}
	for _, tc := range methodCases {
		body := ""
		if tc.method == http.MethodPut || tc.method == http.MethodPost {
			body = mustJSON(t, sampleInput("updated"))
		}
		rec := doReq(mux, tc.method, tc.path, body)
		want(t, rec.Code == tc.want, "%s %s = %d, want %d, body=%s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		if tc.want == http.StatusMethodNotAllowed {
			want(t, rec.Header().Get("Allow") != "", "405 must set Allow header for %s %s", tc.method, tc.path)
		}
	}
}

func TestAPICRUD(t *testing.T) {
	_, mux := newTestAPI(t)
	rec := doReq(mux, http.MethodGet, "/api/vm-templates", "")
	want(t, rec.Code == http.StatusOK, "list empty = %d", rec.Code)
	var list struct {
		Templates []Template `json:"templates"`
		Count     int        `json:"count"`
	}
	decodeResp(t, rec, &list)
	want(t, list.Count == 0 && list.Templates != nil && len(list.Templates) == 0, "empty list = %#v", list)

	for _, body := range []string{"{", `{"name":"x","bogus":1}`, mustJSON(t, sampleInput("trailing")) + "{}"} {
		rec = doReq(mux, http.MethodPost, "/api/vm-templates", body)
		want(t, rec.Code == http.StatusBadRequest, "bad create %q = %d", body, rec.Code)
	}
	tooBig := `{"name":"` + strings.Repeat("a", int(maxBodyBytes)+100) + `"}`
	rec = doReq(mux, http.MethodPost, "/api/vm-templates", tooBig)
	want(t, rec.Code == http.StatusRequestEntityTooLarge, "oversized create = %d", rec.Code)
	sentinel := "ZZSECRET33"
	bad := sampleInput("bad")
	bad.ImageRef = sentinel + ";rm"
	rec = doReq(mux, http.MethodPost, "/api/vm-templates", mustJSON(t, bad))
	want(t, rec.Code == http.StatusBadRequest, "invalid create = %d", rec.Code)
	want(t, !strings.Contains(rec.Body.String(), sentinel), "error echoed input: %s", rec.Body.String())

	rec = doReq(mux, http.MethodPost, "/api/vm-templates", mustJSON(t, sampleInput("tmpl-a")))
	want(t, rec.Code == http.StatusCreated, "create = %d, body=%s", rec.Code, rec.Body.String())
	var created Template
	decodeResp(t, rec, &created)
	want(t, created.ID != "" && created.Name == "tmpl-a" && created.DefaultVCPUs == 2, "created = %+v", created)

	dup := sampleInput("TMPL-A")
	rec = doReq(mux, http.MethodPost, "/api/vm-templates", mustJSON(t, dup))
	want(t, rec.Code == http.StatusConflict, "duplicate create = %d, body=%s", rec.Code, rec.Body.String())

	rec = doReq(mux, http.MethodGet, "/api/vm-templates", "")
	want(t, rec.Code == http.StatusOK, "list = %d", rec.Code)
	decodeResp(t, rec, &list)
	want(t, list.Count == 1 && list.Templates[0].ID == created.ID, "list = %#v", list)

	rec = doReq(mux, http.MethodGet, "/api/vm-templates/"+created.ID, "")
	want(t, rec.Code == http.StatusOK, "get = %d", rec.Code)
	want(t, rec.Header().Get("Content-Type") == "application/json" && rec.Header().Get("Cache-Control") == "no-store", "headers = %v", rec.Header())
	rec = doReq(mux, http.MethodGet, "/api/vm-templates/missing", "")
	want(t, rec.Code == http.StatusNotFound, "get missing = %d", rec.Code)

	upd := sampleInput("tmpl-a2")
	upd.DefaultVCPUs = 4
	rec = doReq(mux, http.MethodPut, "/api/vm-templates/"+created.ID, mustJSON(t, upd))
	want(t, rec.Code == http.StatusOK, "update = %d, body=%s", rec.Code, rec.Body.String())
	var updated Template
	decodeResp(t, rec, &updated)
	want(t, updated.ID == created.ID && updated.Name == "tmpl-a2" && updated.DefaultVCPUs == 4, "updated = %+v", updated)
	rec = doReq(mux, http.MethodPut, "/api/vm-templates/missing", mustJSON(t, upd))
	want(t, rec.Code == http.StatusNotFound, "update missing = %d", rec.Code)

	rec = doReq(mux, http.MethodPost, "/api/vm-templates", mustJSON(t, sampleInput("tmpl-b")))
	want(t, rec.Code == http.StatusCreated, "create b = %d", rec.Code)
	var second Template
	decodeResp(t, rec, &second)
	conflict := sampleInput("TMPL-A2")
	rec = doReq(mux, http.MethodPut, "/api/vm-templates/"+second.ID, mustJSON(t, conflict))
	want(t, rec.Code == http.StatusConflict, "update conflict = %d", rec.Code)
	for _, body := range []string{"{", mustJSON(t, TemplateInput{Name: "x"}), `{"name":"x","bogus":1}`} {
		rec = doReq(mux, http.MethodPut, "/api/vm-templates/"+second.ID, body)
		want(t, rec.Code == http.StatusBadRequest, "bad update %q = %d", body, rec.Code)
	}

	rec = doReq(mux, http.MethodDelete, "/api/vm-templates/"+second.ID, "")
	want(t, rec.Code == http.StatusNoContent && rec.Body.Len() == 0, "delete = %d body=%q", rec.Code, rec.Body.String())
	rec = doReq(mux, http.MethodGet, "/api/vm-templates/"+second.ID, "")
	want(t, rec.Code == http.StatusNotFound, "get deleted = %d", rec.Code)
	rec = doReq(mux, http.MethodDelete, "/api/vm-templates/"+second.ID, "")
	want(t, rec.Code == http.StatusNotFound, "delete missing = %d, body=%s", rec.Code, rec.Body.String())
}

func TestAPICloudInitAndCompile(t *testing.T) {
	s, mux := newTestAPI(t)
	ctx := context.Background()
	libvirt, err := s.Create(ctx, sampleInput("libvirt-base"))
	wantNoErr(t, err)
	proxmox, err := s.Create(ctx, proxmoxTemplate("proxmox-base"))
	wantNoErr(t, err)

	renderReq := map[string]any{"hostname": "web-01", "sshAuthorizedKeys": []string{testKey1}}
	rec := doReq(mux, http.MethodPost, "/api/vm-templates/"+libvirt.ID+"/render-cloudinit", mustJSON(t, renderReq))
	want(t, rec.Code == http.StatusOK, "render = %d, body=%s", rec.Code, rec.Body.String())
	var ci CloudInit
	decodeResp(t, rec, &ci)
	want(t, strings.HasPrefix(ci.UserData, "#cloud-config\n") && strings.Contains(ci.UserData, "name: ubuntu") && strings.Contains(ci.UserData, "web-01"), "userData = %q", ci.UserData)
	want(t, strings.Contains(ci.NetworkConfig, "version: 2") && strings.Contains(ci.NetworkConfig, "dhcp4: true"), "networkConfig = %q", ci.NetworkConfig)

	staticReq := map[string]any{
		"hostname": "static-01", "username": "alice", "sshAuthorizedKeys": []string{testKey1},
		"packages": []string{"curl"}, "network": map[string]any{"mode": "static", "cidr": "192.168.10.50/24", "gateway": "192.168.10.1", "dns": []string{"1.1.1.1"}},
	}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+libvirt.ID+"/render-cloudinit", mustJSON(t, staticReq))
	want(t, rec.Code == http.StatusOK, "static render = %d, body=%s", rec.Code, rec.Body.String())
	decodeResp(t, rec, &ci)
	want(t, strings.Contains(ci.NetworkConfig, "192.168.10.50/24") && strings.Contains(ci.UserData, "alice"), "static output = %+v", ci)

	sentinel := "ZZSECRET44"
	badRender := map[string]any{"hostname": sentinel, "sshAuthorizedKeys": []string{testKey1}}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+libvirt.ID+"/render-cloudinit", mustJSON(t, badRender))
	want(t, rec.Code == http.StatusBadRequest, "bad render = %d", rec.Code)
	want(t, !strings.Contains(rec.Body.String(), sentinel), "render error echoed input: %s", rec.Body.String())
	for _, body := range []string{"{", `{"hostname":"web-01","sshAuthorizedKeys":["` + testKey1 + `"],"bogus":1}`} {
		rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+libvirt.ID+"/render-cloudinit", body)
		want(t, rec.Code == http.StatusBadRequest, "bad render body %q = %d", body, rec.Code)
	}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+libvirt.ID+"/render-cloudinit", tooBigJSON())
	want(t, rec.Code == http.StatusRequestEntityTooLarge, "oversized render = %d", rec.Code)
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/missing/render-cloudinit", mustJSON(t, renderReq))
	want(t, rec.Code == http.StatusNotFound, "render missing template = %d", rec.Code)

	compileReq := map[string]any{"vmName": "web-02", "cloudInit": map[string]any{"hostname": "web-02", "sshAuthorizedKeys": []string{testKey1}}}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+libvirt.ID+"/compile-provision", mustJSON(t, compileReq))
	want(t, rec.Code == http.StatusOK, "compile libvirt = %d, body=%s", rec.Code, rec.Body.String())
	var spec plugin.TaskSpec
	decodeResp(t, rec, &spec)
	want(t, len(spec.Steps) == 4 && spec.Steps[1].Module == "ansible.builtin.copy" && spec.Steps[3].Module == "ansible.builtin.command", "libvirt spec = %#v", spec)
	assertNoShell(t, spec)

	compileProxmox := map[string]any{"vmName": "db-01", "vmID": 201, "templateVMID": 9000}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+proxmox.ID+"/compile-provision", mustJSON(t, compileProxmox))
	want(t, rec.Code == http.StatusOK, "compile proxmox = %d, body=%s", rec.Code, rec.Body.String())
	decodeResp(t, rec, &spec)
	want(t, len(spec.Steps) == 2 && spec.Steps[0].Module == "ansible.builtin.command", "proxmox spec = %#v", spec)
	want(t, slices.Equal(argvOf(t, spec.Steps[0]), []string{"qm", "clone", "9000", "201", "--name", "db-01", "--full"}), "clone argv = %#v", argvOf(t, spec.Steps[0]))
	assertNoShell(t, spec)

	badCompile := map[string]any{"vmName": "db-02", "vmID": 99, "templateVMID": 9000}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+proxmox.ID+"/compile-provision", mustJSON(t, badCompile))
	want(t, rec.Code == http.StatusBadRequest, "bad compile = %d", rec.Code)
	for _, body := range []string{"{", `{"vmName":"db-02","bogus":1}`} {
		rec = doReq(mux, http.MethodPost, "/api/vm-templates/"+proxmox.ID+"/compile-provision", body)
		want(t, rec.Code == http.StatusBadRequest, "bad compile body %q = %d", body, rec.Code)
	}
	rec = doReq(mux, http.MethodPost, "/api/vm-templates/missing/compile-provision", mustJSON(t, compileProxmox))
	want(t, rec.Code == http.StatusNotFound, "compile missing template = %d", rec.Code)

	wantNoErr(t, s.Close())
	rec = doReq(mux, http.MethodGet, "/api/vm-templates", "")
	want(t, rec.Code == http.StatusInternalServerError, "closed store list = %d", rec.Code)
	want(t, strings.Contains(rec.Body.String(), "internal server error"), "closed store body = %s", rec.Body.String())
}
func tooBigJSON() string { return `{"name":"` + strings.Repeat("a", int(maxBodyBytes)+100) + `"}` }
