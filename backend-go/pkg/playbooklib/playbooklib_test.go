package playbooklib

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var expectedIDs = []string{
	"security-patching", "container-prune", "journal-vacuum",
	"ntp-sync", "firewall-audit", "disk-health-check",
}

func TestCatalogDeterministicAndComplete(t *testing.T) {
	jobs := Jobs()
	if len(jobs) != len(expectedIDs) {
		t.Fatalf("Jobs() = %d, want %d", len(jobs), len(expectedIDs))
	}
	for i, id := range expectedIDs {
		job := jobs[i]
		if job.ID != id {
			t.Fatalf("job %d id = %q, want %q", i, job.ID, id)
		}
		if job.Name == "" || job.Category == "" || job.Description == "" {
			t.Fatalf("job %s missing metadata: %+v", id, job)
		}
		if !job.SupportsCheckMode {
			t.Fatalf("job %s must support check mode", id)
		}
		if job.RiskLevel != "low" && job.RiskLevel != "medium" && job.RiskLevel != "high" {
			t.Fatalf("job %s risk = %q", id, job.RiskLevel)
		}
		if len(job.Params) == 0 {
			t.Fatalf("job %s has no params", id)
		}
		for _, p := range job.Params {
			if p.Name == "" || p.Type == "" || p.Description == "" {
				t.Fatalf("job %s has incomplete param: %+v", id, p)
			}
			switch p.Type {
			case TypeEnum:
				if len(p.Enum) < 2 {
					t.Fatalf("enum param %s has too few options", p.Name)
				}
			case TypeInt:
				if p.Min == nil || p.Max == nil || *p.Min >= *p.Max {
					t.Fatalf("int param %s has invalid bounds", p.Name)
				}
			case TypeBool, TypeString:
			default:
				t.Fatalf("param %s has unknown type %q", p.Name, p.Type)
			}
		}
		if again := Jobs()[i]; again.ID != job.ID || len(again.Params) != len(job.Params) {
			t.Fatalf("catalog not deterministic for %s", id)
		}
	}
}

func TestGetJobCopiesAndLookup(t *testing.T) {
	job, ok := GetJob("disk-health-check")
	if !ok {
		t.Fatal("GetJob(disk-health-check) not found")
	}
	job.Params[0].Pattern = "mutated"
	job.Params[1].Enum[0] = "mutated"
	job.Params[0].Min = nil
	fresh, _ := GetJob("disk-health-check")
	if fresh.Params[0].Pattern == "mutated" || fresh.Params[1].Enum[0] == "mutated" {
		t.Fatal("GetJob returned shared catalog storage")
	}
	if fresh.Params[0].Required {
		t.Fatal("disk device must be optional with a default")
	}
	all := Jobs()
	all[0].Params[0].Enum[0] = "mutated"
	if Jobs()[0].Params[0].Enum[0] == "mutated" {
		t.Fatal("Jobs returned shared catalog storage")
	}
	if _, ok := GetJob("does-not-exist"); ok {
		t.Fatal("GetJob(unknown) succeeded")
	}
}

func TestValidationDefaults(t *testing.T) {
	cases := map[string]map[string]any{
		"security-patching": {"manager": "apt", "securityOnly": false},
		"container-prune":   {"runtime": "podman", "olderThanHours": 24},
		"journal-vacuum":    {"retentionDays": 14, "maxSizeMB": 500},
		"ntp-sync":          {"service": "chronyd", "checkOnly": false},
		"firewall-audit":    {"backend": "firewalld"},
		"disk-health-check": {"device": "/dev/sda", "test": "short"},
	}
	for id, want := range cases {
		job, _ := GetJob(id)
		got, err := ValidateParams(job, nil)
		if err != nil {
			t.Fatalf("ValidateParams(%s) error: %v", id, err)
		}
		for key, value := range want {
			if got[key] != value {
				t.Fatalf("%s default %s = %v, want %v", id, key, got[key], value)
			}
		}
	}
}

func TestValidationRejectsBadParams(t *testing.T) {
	disk, _ := GetJob("disk-health-check")
	container, _ := GetJob("container-prune")
	apt, _ := GetJob("security-patching")
	ntp, _ := GetJob("ntp-sync")
	cases := []struct {
		name    string
		job     Job
		params  map[string]any
		secrets []string
	}{
		{"unknown key", disk, map[string]any{"evil": "secret-value"}, []string{"evil", "secret-value"}},
		{"null value", disk, map[string]any{"device": nil}, nil},
		{"empty string", disk, map[string]any{"device": ""}, nil},
		{"at file string", disk, map[string]any{"device": "@/etc/passwd"}, []string{"@/etc/passwd"}},
		{"leading dash", disk, map[string]any{"device": "-/dev/sda"}, []string{"-/dev/sda"}},
		{"newline", disk, map[string]any{"device": "/dev/sda\nx"}, []string{"/dev/sda"}},
		{"carriage return", disk, map[string]any{"device": "/dev/sda\rx"}, nil},
		{"control char", disk, map[string]any{"device": "/dev/sda\x07"}, []string{"\x07"}},
		{"path escape", disk, map[string]any{"device": "/etc/passwd"}, []string{"/etc/passwd"}},
		{"dotdot", disk, map[string]any{"device": "/dev/../etc/shadow"}, []string{"shadow"}},
		{"string for int", container, map[string]any{"olderThanHours": "24"}, []string{"24"}},
		{"fractional float", container, map[string]any{"olderThanHours": 1.5}, []string{"1.5"}},
		{"NaN", container, map[string]any{"olderThanHours": math.NaN()}, nil},
		{"Inf", container, map[string]any{"olderThanHours": math.Inf(1)}, nil},
		{"-Inf", container, map[string]any{"olderThanHours": math.Inf(-1)}, nil},
		{"huge float", container, map[string]any{"olderThanHours": 1e20}, nil},
		{"bool for int", container, map[string]any{"olderThanHours": true}, nil},
		{"int for bool", apt, map[string]any{"securityOnly": 1}, nil},
		{"string for bool", apt, map[string]any{"securityOnly": "true"}, []string{"true"}},
		{"int for string", disk, map[string]any{"device": 42}, nil},
		{"below min", container, map[string]any{"olderThanHours": 0}, nil},
		{"above max", container, map[string]any{"olderThanHours": 8761}, nil},
		{"bad enum", container, map[string]any{"runtime": "lxc"}, []string{"lxc"}},
		{"enum at", apt, map[string]any{"manager": "@apt"}, nil},
		{"enum dash", apt, map[string]any{"manager": "-apt"}, nil},
		{"enum control", ntp, map[string]any{"service": "chronyd\x00"}, nil},
		{"enum wrong type", apt, map[string]any{"manager": 1}, nil},
		{"null enum", apt, map[string]any{"manager": nil}, nil},
		{"int32 overflow", container, map[string]any{"olderThanHours": int64(1) << 62}, nil},
		{"bad json number", container, map[string]any{"olderThanHours": json.Number("1.5")}, nil},
		{"string invalid json number", container, map[string]any{"olderThanHours": json.Number("secret")}, []string{"secret"}},
		{"unsupported type", Job{Params: []ParamSpec{{Name: "x", Type: ParamType("weird")}}}, map[string]any{"x": "v"}, nil},
		{"missing required no default", Job{Params: []ParamSpec{{Name: "x", Type: TypeString, Required: true}}}, nil, nil},
		{"apt securityOnly true", apt, map[string]any{"manager": "apt", "securityOnly": true}, nil},
		{"default manager securityOnly true", apt, map[string]any{"securityOnly": true}, nil},
		{"apk securityOnly true", apt, map[string]any{"manager": "apk", "securityOnly": true}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateParams(tc.job, tc.params)
			if err == nil {
				t.Fatal("expected validation error")
			}
			for _, secret := range tc.secrets {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error echoed input %q: %v", secret, err)
				}
			}
		})
	}
}

func TestValidationAcceptsNumericFormsAndValidStrings(t *testing.T) {
	container, _ := GetJob("container-prune")
	disk, _ := GetJob("disk-health-check")
	for _, raw := range []any{48, int32(48), int64(48), float32(48), float64(48), json.Number("48")} {
		got, err := ValidateParams(container, map[string]any{"olderThanHours": raw})
		if err != nil || got["olderThanHours"] != 48 {
			t.Fatalf("olderThanHours %T(%v) -> %v, %v", raw, raw, got, err)
		}
	}
	for _, device := range []string{"/dev/sda", "/dev/nvme0n1", "/dev/sd[a-z]", "/dev/disk/by-id/ata-X_1"} {
		got, err := ValidateParams(disk, map[string]any{"device": device, "test": "long"})
		if err != nil || got["device"] != device || got["test"] != "long" {
			t.Fatalf("device %q -> %v, %v", device, got, err)
		}
	}
	if _, err := ValidateParams(disk, map[string]any{"device": "/dev/sda"}); err != nil {
		t.Fatalf("ValidateParams valid: %v", err)
	}
}

func decodeTasks(t *testing.T, document string) []map[string]any {
	t.Helper()
	var plays []map[string]any
	if err := yaml.Unmarshal([]byte(document), &plays); err != nil {
		t.Fatalf("decode YAML: %v\n%s", err, document)
	}
	if len(plays) != 1 {
		t.Fatalf("plays = %d, want 1", len(plays))
	}
	raw, ok := plays[0]["tasks"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("tasks missing in %s", document)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		task, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("task is not a map: %#v", item)
		}
		out = append(out, task)
	}
	return out
}

func moduleArgs(t *testing.T, task map[string]any, module string) map[string]any {
	t.Helper()
	raw, ok := task[module]
	if !ok {
		t.Fatalf("task missing module %s: %#v", module, task)
	}
	args, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("module %s args = %#v", module, raw)
	}
	return args
}

func argvOf(t *testing.T, task map[string]any) []string {
	t.Helper()
	args := moduleArgs(t, task, "ansible.builtin.command")
	raw, ok := args["argv"].([]any)
	if !ok {
		t.Fatalf("argv = %#v", args["argv"])
	}
	out := make([]string, len(raw))
	for i, v := range raw {
		out[i] = v.(string)
	}
	return out
}

func TestRenderAllJobsDeterministicAndCheckMode(t *testing.T) {
	for _, id := range expectedIDs {
		for _, checkMode := range []bool{false, true} {
			res, err := Render(id, RenderRequest{TargetHost: "node-01.example", CheckMode: checkMode})
			if err != nil {
				t.Fatalf("Render(%s, check=%v): %v", id, checkMode, err)
			}
			if res.ID != id || res.TargetHost != "node-01.example" || res.CheckMode != checkMode {
				t.Fatalf("Render result mismatch: %+v", res)
			}
			if !strings.HasPrefix(res.YAML, "# Generated by ATC Playbook Library job "+id) {
				t.Fatalf("missing header: %s", res.YAML)
			}
			if strings.Contains(res.YAML, "ansible.builtin.shell") {
				t.Fatalf("job %s used shell: %s", id, res.YAML)
			}
			if strings.Contains(res.YAML, "failed_when") {
				t.Fatalf("job %s masked failures: %s", id, res.YAML)
			}
			tasks := decodeTasks(t, res.YAML)
			for _, task := range tasks {
				if task["name"] == "" || task["name"] == nil {
					t.Fatal("task missing name")
				}
				cm, hasCheck := task["check_mode"]
				if checkMode && cm != true {
					t.Fatalf("job %s task missing check_mode true: %#v", id, task)
				}
				if !checkMode && hasCheck {
					t.Fatalf("job %s unexpected check_mode: %#v", id, task)
				}
			}
			again, err := Render(id, RenderRequest{TargetHost: "node-01.example", CheckMode: checkMode})
			if err != nil || again.YAML != res.YAML {
				t.Fatalf("Render(%s) not deterministic", id)
			}
		}
	}
}

func TestRenderJobVariants(t *testing.T) {
	t.Run("security-patching", func(t *testing.T) {
		for _, tc := range []struct {
			manager      string
			securityOnly bool
		}{
			{"apt", false}, {"dnf", true}, {"dnf", false}, {"apk", false},
		} {
			res, err := Render("security-patching", RenderRequest{TargetHost: "h1", Params: map[string]any{
				"manager": tc.manager, "securityOnly": tc.securityOnly}})
			if err != nil {
				t.Fatalf("%s: %v", tc.manager, err)
			}
			tasks := decodeTasks(t, res.YAML)
			if len(tasks) != 1 {
				t.Fatalf("%s tasks = %d", tc.manager, len(tasks))
			}
			if tc.manager == "apt" {
				args := moduleArgs(t, tasks[0], "ansible.builtin.apt")
				if args["upgrade"] != "dist" || args["update_cache"] != true {
					t.Fatalf("apt args = %#v", args)
				}
			}
			if tc.manager == "dnf" {
				args := moduleArgs(t, tasks[0], "ansible.builtin.dnf")
				_, hasSecurity := args["security"]
				if hasSecurity != tc.securityOnly {
					t.Fatalf("dnf args = %#v", args)
				}
			}
			if tc.manager == "apk" {
				argv := argvOf(t, tasks[0])
				if strings.Join(argv, " ") != "apk upgrade --no-cache" {
					t.Fatalf("apk argv = %#v", argv)
				}
			}
		}
		for _, manager := range []string{"apt", "apk"} {
			_, err := Render("security-patching", RenderRequest{TargetHost: "h1", Params: map[string]any{
				"manager": manager, "securityOnly": true}})
			if err == nil {
				t.Fatalf("%s accepted securityOnly=true", manager)
			}
			if strings.Contains(err.Error(), manager) {
				t.Fatalf("%s error echoed manager: %v", manager, err)
			}
		}
	})
	t.Run("container-prune", func(t *testing.T) {
		for _, runtime := range []string{"podman", "docker"} {
			res, err := Render("container-prune", RenderRequest{TargetHost: "h1", Params: map[string]any{
				"runtime": runtime, "olderThanHours": 48}})
			if err != nil {
				t.Fatal(err)
			}
			argv := argvOf(t, decodeTasks(t, res.YAML)[0])
			want := runtime + " system prune -f --filter until=48h"
			if strings.Join(argv, " ") != want {
				t.Fatalf("argv = %#v, want %s", argv, want)
			}
		}
	})
	t.Run("journal-vacuum", func(t *testing.T) {
		res, err := Render("journal-vacuum", RenderRequest{TargetHost: "h1", Params: map[string]any{
			"retentionDays": 7, "maxSizeMB": 250}})
		if err != nil {
			t.Fatal(err)
		}
		tasks := decodeTasks(t, res.YAML)
		if got := strings.Join(argvOf(t, tasks[0]), " "); got != "journalctl --vacuum-time=7d" {
			t.Fatalf("first argv = %q", got)
		}
		if got := strings.Join(argvOf(t, tasks[1]), " "); got != "journalctl --vacuum-size=250M" {
			t.Fatalf("second argv = %q", got)
		}
	})
	t.Run("ntp-sync", func(t *testing.T) {
		res, err := Render("ntp-sync", RenderRequest{TargetHost: "h1", Params: map[string]any{
			"service": "systemd-timesyncd", "checkOnly": false}})
		if err != nil {
			t.Fatal(err)
		}
		args := moduleArgs(t, decodeTasks(t, res.YAML)[0], "ansible.builtin.systemd")
		if args["name"] != "systemd-timesyncd" || args["state"] != "restarted" || args["enabled"] != true {
			t.Fatalf("systemd args = %#v", args)
		}
		res, err = Render("ntp-sync", RenderRequest{TargetHost: "h1", Params: map[string]any{"checkOnly": true}})
		if err != nil {
			t.Fatal(err)
		}
		task := decodeTasks(t, res.YAML)[0]
		if task["changed_when"] != false {
			t.Fatalf("read-only task = %#v", task)
		}
		if _, has := task["failed_when"]; has {
			t.Fatalf("read-only task masks failures: %#v", task)
		}
		if got := strings.Join(argvOf(t, task), " "); got != "timedatectl show --property=NTPSynchronized" {
			t.Fatalf("ntp argv = %q", got)
		}
	})
	t.Run("firewall-audit", func(t *testing.T) {
		want := map[string]string{
			"firewalld": "firewall-cmd --list-all",
			"nftables":  "nft list ruleset",
			"ufw":       "ufw status verbose",
			"iptables":  "iptables -S",
		}
		for backend, expected := range want {
			res, err := Render("firewall-audit", RenderRequest{TargetHost: "h1", Params: map[string]any{"backend": backend}})
			if err != nil {
				t.Fatal(err)
			}
			task := decodeTasks(t, res.YAML)[0]
			if got := strings.Join(argvOf(t, task), " "); got != expected {
				t.Fatalf("%s argv = %q", backend, got)
			}
			if task["changed_when"] != false {
				t.Fatalf("%s task not read-only", backend)
			}
			if _, has := task["failed_when"]; has {
				t.Fatalf("%s task masks failures", backend)
			}
		}
	})
	t.Run("disk-health-check", func(t *testing.T) {
		res, err := Render("disk-health-check", RenderRequest{TargetHost: "h1", Params: map[string]any{
			"device": "/dev/nvme0n1", "test": "long"}})
		if err != nil {
			t.Fatal(err)
		}
		tasks := decodeTasks(t, res.YAML)
		if got := strings.Join(argvOf(t, tasks[0]), " "); got != "smartctl -H /dev/nvme0n1" {
			t.Fatalf("health argv = %q", got)
		}
		if got := strings.Join(argvOf(t, tasks[1]), " "); got != "smartctl -t long /dev/nvme0n1" {
			t.Fatalf("selftest argv = %q", got)
		}
		for _, task := range tasks {
			if task["changed_when"] != false {
				t.Fatalf("disk task not read-only: %#v", task)
			}
			if _, has := task["failed_when"]; has {
				t.Fatalf("disk task masks failures: %#v", task)
			}
		}
	})
}

func TestHostnameAllowlistAndRenderErrors(t *testing.T) {
	if got, err := ValidateHostname("a"); err != nil || got != "a" {
		t.Fatalf("single host failed: %q %v", got, err)
	}
	validMax := "a" + strings.Repeat("b", 252)
	if _, err := ValidateHostname(validMax); err != nil {
		t.Fatalf("253 length host failed: %v", err)
	}
	bad := []string{"", "a" + strings.Repeat("b", 253), "-host", ".host", "host name", "host/name", "host*", "host\nname", "hôst"}
	for _, host := range bad {
		if _, err := ValidateHostname(host); err == nil {
			t.Fatalf("ValidateHostname(%q) succeeded", host)
		}
		if err := RenderRequestError(host); err == nil {
			t.Fatalf("Render accepted host %q", host)
		}
	}
	if _, err := Render("missing", RenderRequest{TargetHost: "h1"}); err == nil {
		t.Fatal("Render(unknown) succeeded")
	}
	if _, err := buildSteps("missing", map[string]any{}); err == nil {
		t.Fatal("buildSteps(known) succeeded")
	}
}
func RenderRequestError(host string) error {
	_, err := Render("ntp-sync", RenderRequest{TargetHost: host})
	return err
}

func TestUnsupportedJobRendererAndValidationBranches(t *testing.T) {
	job := Job{ID: "no-renderer", Name: "No Renderer", RiskLevel: "low",
		Params: []ParamSpec{{Name: "limit", Type: TypeInt, Min: func() *int { v := 1; return &v }(), Max: func() *int { v := 3; return &v }()}}}
	if _, err := ValidateParams(job, map[string]any{"limit": 2}); err != nil {
		t.Fatalf("valid custom job: %v", err)
	}
	if _, err := ValidateParams(job, map[string]any{"limit": 4}); err == nil {
		t.Fatal("max bound not enforced")
	}
	if _, _, err := renderJob(job, RenderRequest{TargetHost: "h1"}); err == nil {
		t.Fatal("renderJob(no-renderer) succeeded")
	}
	// A valid render whose parameter map is inserted in different order stays identical.
	jobNT, _ := GetJob("firewall-audit")
	paramsA := map[string]any{"backend": "nftables"}
	paramsB := map[string]any{}
	for k, v := range paramsA {
		paramsB[k] = v
	}
	a, _, errA := renderJob(jobNT, RenderRequest{TargetHost: "h1", Params: paramsA})
	b, _, errB := renderJob(jobNT, RenderRequest{TargetHost: "h1", Params: paramsB})
	if errA != nil || errB != nil || a.YAML != b.YAML {
		t.Fatalf("render not deterministic: %v %v", errA, errB)
	}
}

type fakeStager struct {
	requests []StageRequest
	receipt  StageReceipt
	err      error
}

func (f *fakeStager) StageTask(ctx context.Context, req StageRequest) (StageReceipt, error) {
	f.requests = append(f.requests, req)
	return f.receipt, f.err
}

func newMux(stager QueueStager) *http.ServeMux {
	mux := http.NewServeMux()
	NewAPI(stager).Register(mux)
	return mux
}
func do(mux *http.ServeMux, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestAPIReadRoutesAndStatusMatrix(t *testing.T) {
	mux := newMux(nil)
	rec := do(mux, http.MethodGet, "/api/playbook-library", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	body := decodeMap(t, rec)
	if body["count"] != float64(6) {
		t.Fatalf("list count = %v", body["count"])
	}
	jobs, ok := body["jobs"].([]any)
	if !ok || len(jobs) != 6 {
		t.Fatalf("jobs = %#v", body["jobs"])
	}
	rec = do(mux, http.MethodGet, "/api/playbook-library?category=security", "")
	if rec.Code != http.StatusOK || decodeMap(t, rec)["count"] != float64(2) {
		t.Fatalf("category filter status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = do(mux, http.MethodGet, "/api/playbook-library?category=nope", "")
	if rec.Code != http.StatusOK || decodeMap(t, rec)["count"] != float64(0) {
		t.Fatalf("unknown category status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = do(mux, http.MethodGet, "/api/playbook-library/security-patching", "")
	if rec.Code != http.StatusOK || decodeMap(t, rec)["id"] != "security-patching" {
		t.Fatalf("get status=%d body=%s", rec.Code, rec.Body.String())
	}
	statusCases := []struct {
		method, target string
		code           int
		allow          string
	}{
		{http.MethodPost, "/api/playbook-library", http.StatusMethodNotAllowed, "GET"},
		{http.MethodGet, "/api/playbook-library/missing", http.StatusNotFound, ""},
		{http.MethodPost, "/api/playbook-library/security-patching", http.StatusMethodNotAllowed, "GET"},
		{http.MethodGet, "/api/playbook-library/", http.StatusNotFound, ""},
		{http.MethodGet, "/api/playbook-library/security-patching/render/extra", http.StatusNotFound, ""},
		{http.MethodGet, "/api/playbook-library/security-patching/bogus", http.StatusNotFound, ""},
		{http.MethodPost, "/api/playbook-library/missing/render", http.StatusNotFound, ""},
		{http.MethodGet, "/api/playbook-library/security-patching/render", http.StatusMethodNotAllowed, "POST"},
		{http.MethodGet, "/api/playbook-library/security-patching/stage", http.StatusMethodNotAllowed, "POST"},
		{http.MethodPost, "/api/playbook-library/security-patching/render/", http.StatusNotFound, ""},
	}
	for _, tc := range statusCases {
		rec := do(mux, tc.method, tc.target, "")
		if rec.Code != tc.code {
			t.Fatalf("%s %s = %d, want %d (%s)", tc.method, tc.target, rec.Code, tc.code, rec.Body.String())
		}
		if tc.allow != "" && rec.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.target, rec.Header().Get("Allow"), tc.allow)
		}
	}
}

func TestAPIRenderValidationAndLimits(t *testing.T) {
	mux := newMux(nil)
	valid := `{"targetHost":"host1","checkMode":true,"params":{"manager":"dnf"}}`
	rec := do(mux, http.MethodPost, "/api/playbook-library/security-patching/render", valid)
	if rec.Code != http.StatusOK {
		t.Fatalf("render status = %d %s", rec.Code, rec.Body.String())
	}
	var result RenderResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != "security-patching" || result.TargetHost != "host1" || !result.CheckMode ||
		!strings.Contains(result.YAML, "check_mode: true") || strings.Contains(result.YAML, "ansible.builtin.shell") {
		t.Fatalf("unexpected render result: %+v", result)
	}
	badCases := []struct {
		name, body string
		code       int
		forbid     string
	}{
		{"unknown field", `{"targetHost":"h1","extra":true}`, http.StatusBadRequest, "extra"},
		{"trailing json", `{"targetHost":"h1"} {"targetHost":"h2"}`, http.StatusBadRequest, ""},
		{"trailing junk", `{"targetHost":"h1"} x`, http.StatusBadRequest, ""},
		{"invalid json", `{`, http.StatusBadRequest, ""},
		{"empty body", ``, http.StatusBadRequest, ""},
		{"invalid host", `{"targetHost":"bad host"}`, http.StatusBadRequest, "bad host"},
		{"invalid param", `{"targetHost":"h1","params":{"manager":"@secret"}}`, http.StatusBadRequest, "@secret"},
		{"wrong json type", `{"targetHost":"h1","params":{"manager":1}}`, http.StatusBadRequest, ""},
		{"oversized", `{"targetHost":"h1","params":{"manager":"` + strings.Repeat("a", 17<<10) + `"}}`, http.StatusRequestEntityTooLarge, ""},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(mux, http.MethodPost, "/api/playbook-library/security-patching/render", tc.body)
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.code, rec.Body.String())
			}
			if tc.forbid != "" && strings.Contains(rec.Body.String(), tc.forbid) {
				t.Fatalf("response echoed %q: %s", tc.forbid, rec.Body.String())
			}
		})
	}
}

func TestAPIStageNilSuccessErrorAndValidation(t *testing.T) {
	validBody := `{"targetHost":"host1","checkMode":true,"params":{"manager":"dnf"}}`
	rec := do(newMux(nil), http.MethodPost, "/api/playbook-library/security-patching/stage", validBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil stager status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "unavailable") {
		t.Fatalf("nil stager body = %s", rec.Body.String())
	}

	stager := &fakeStager{receipt: StageReceipt{Staged: true, TaskID: "task-1"}}
	mux := newMux(stager)
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage", validBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("stage status = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMap(t, rec)
	if body["success"] != true || body["staged"] != true || body["taskId"] != "task-1" ||
		body["jobId"] != "security-patching" || body["targetHost"] != "host1" || body["checkMode"] != true {
		t.Fatalf("stage body = %#v", body)
	}
	if len(stager.requests) != 1 {
		t.Fatalf("stager requests = %d", len(stager.requests))
	}
	staged := stager.requests[0]
	if staged.JobID != "security-patching" || staged.JobName != "Security Patching" ||
		staged.TargetHost != "host1" || !staged.CheckMode ||
		staged.Params["manager"] != "dnf" || !strings.Contains(staged.YAML, "check_mode: true") {
		t.Fatalf("staged request = %+v", staged)
	}

	// An explicit receipt JobID/TargetHost is preserved.
	stager.receipt = StageReceipt{Staged: true, TaskID: "task-2", JobID: "custom-job", TargetHost: "custom-host"}
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage", validBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("stage explicit receipt status = %d", rec.Code)
	}
	body = decodeMap(t, rec)
	if body["jobId"] != "custom-job" || body["targetHost"] != "custom-host" {
		t.Fatalf("explicit receipt overwritten: %#v", body)
	}

	before := len(stager.requests)
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage",
		`{"targetHost":"host1","params":{"manager":"@secret"}}`)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "@secret") {
		t.Fatalf("invalid stage = %d %s", rec.Code, rec.Body.String())
	}
	if len(stager.requests) != before {
		t.Fatal("stager called for invalid parameters")
	}
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage",
		`{"targetHost":"host1","unknown":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown stage field = %d", rec.Code)
	}
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage", `{`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad stage json = %d", rec.Code)
	}
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage",
		`{"targetHost":"host1","params":{"manager":"`+strings.Repeat("a", 17<<10)+`"}}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized stage = %d", rec.Code)
	}
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage",
		`{"targetHost":"host1"}`+" ")
	if rec.Code != http.StatusOK {
		t.Fatalf("trailing whitespace stage = %d", rec.Code)
	}

	stager.err = errors.New("secret stager failure")
	rec = do(mux, http.MethodPost, "/api/playbook-library/security-patching/stage", validBody)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret stager failure") {
		t.Fatalf("stager error = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRegisterNilSafety(t *testing.T) {
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	NewAPI(nil).Register(nil)
	// List still works when the stager is nil.
	mux := newMux(nil)
	if rec := do(mux, http.MethodGet, "/api/playbook-library", ""); rec.Code != http.StatusOK {
		t.Fatalf("list with nil stager = %d", rec.Code)
	}
}
