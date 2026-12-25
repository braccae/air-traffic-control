// Package playbooklib provides a curated, validated catalog of Ansible jobs,
// deterministic playbook YAML rendering with a dry-run (check mode), and a
// staging-only seam into the mutation queue.
package playbooklib

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type ParamType string

const (
	TypeString ParamType = "string"
	TypeInt    ParamType = "int"
	TypeBool   ParamType = "bool"
	TypeEnum   ParamType = "enum"
)

type ParamSpec struct {
	Name        string    `json:"name"`
	Type        ParamType `json:"type"`
	Required    bool      `json:"required"`
	Default     any       `json:"default"`
	Min         *int      `json:"min,omitempty"`
	Max         *int      `json:"max,omitempty"`
	Enum        []string  `json:"enum,omitempty"`
	Pattern     string    `json:"pattern,omitempty"`
	Description string    `json:"description"`
}

type Job struct {
	ID                string      `json:"id"`
	Name              string      `json:"name"`
	Category          string      `json:"category"`
	Description       string      `json:"description"`
	RiskLevel         string      `json:"riskLevel"`
	SupportsCheckMode bool        `json:"supportsCheckMode"`
	Params            []ParamSpec `json:"params"`
}

func enumParam(name, def string, options []string, desc string) ParamSpec {
	return ParamSpec{Name: name, Type: TypeEnum, Default: def, Enum: options, Description: desc}
}
func intParam(name string, def, min, max int, desc string) ParamSpec {
	return ParamSpec{Name: name, Type: TypeInt, Default: def, Min: &min, Max: &max, Description: desc}
}
func boolParam(name, desc string, def bool) ParamSpec {
	return ParamSpec{Name: name, Type: TypeBool, Default: def, Description: desc}
}
func buildCatalog() []Job {
	newJob := func(id, name, category, description, risk string, params ...ParamSpec) Job {
		return Job{ID: id, Name: name, Category: category, Description: description, RiskLevel: risk, SupportsCheckMode: true, Params: params}
	}
	return []Job{
		newJob("security-patching", "Security Patching", "security", "Apply package updates, optionally restricted to security updates on dnf.", "high",
			enumParam("manager", "apt", []string{"apt", "dnf", "apk"}, "Package manager to use."), boolParam("securityOnly", "Apply only security updates (dnf only).", false)),
		newJob("container-prune", "Container Prune", "maintenance", "Prune unused container resources older than a number of hours.", "medium",
			enumParam("runtime", "podman", []string{"podman", "docker"}, "Container runtime to prune."), intParam("olderThanHours", 24, 1, 8760, "Only prune resources older than this many hours.")),
		newJob("journal-vacuum", "Journal Vacuum", "maintenance", "Vacuum systemd journal entries by retention time and maximum size.", "medium",
			intParam("retentionDays", 14, 1, 3650, "Keep journal entries for this many days."), intParam("maxSizeMB", 500, 1, 1048576, "Maximum journal size in megabytes.")),
		newJob("ntp-sync", "NTP Sync", "network", "Check or restart the host time synchronization service.", "low",
			enumParam("service", "chronyd", []string{"chronyd", "systemd-timesyncd"}, "Time synchronization service."), boolParam("checkOnly", "Only report the synchronization state.", false)),
		newJob("firewall-audit", "Firewall Audit", "security", "Read-only audit of the active firewall configuration.", "low",
			enumParam("backend", "firewalld", []string{"firewalld", "nftables", "ufw", "iptables"}, "Firewall backend to inspect.")),
		newJob("disk-health-check", "Disk Health Check", "storage", "Inspect SMART health and run a short or long disk self-test.", "low",
			ParamSpec{Name: "device", Type: TypeString, Required: false, Default: "/dev/sda", Pattern: `^/dev/[A-Za-z0-9][A-Za-z0-9._*?\[\]/-]*$`, Description: "Device path or glob under /dev."},
			enumParam("test", "short", []string{"short", "long"}, "SMART self-test type.")),
	}
}

func Jobs() []Job { return buildCatalog() }

func GetJob(id string) (Job, bool) {
	for _, job := range buildCatalog() {
		if job.ID == id {
			return job, true
		}
	}
	return Job{}, false
}

func ValidateParams(job Job, params map[string]any) (map[string]any, error) {
	specs := make(map[string]ParamSpec, len(job.Params))
	for _, p := range job.Params {
		specs[p.Name] = p
	}
	for key := range params {
		if _, ok := specs[key]; !ok {
			return nil, errors.New("invalid parameter: unknown parameter")
		}
	}
	out := make(map[string]any, len(job.Params))
	for _, spec := range job.Params {
		raw, present := params[spec.Name]
		if !present {
			if spec.Default != nil {
				out[spec.Name] = spec.Default
				continue
			}
			if spec.Required {
				return nil, fmt.Errorf("invalid parameter: %q is required", spec.Name)
			}
			continue
		}
		if raw == nil {
			return nil, errors.New("invalid parameter: value must not be null")
		}
		val, err := validateParam(spec, raw)
		if err != nil {
			return nil, fmt.Errorf("invalid parameter: %w", err)
		}
		out[spec.Name] = val
	}
	if job.ID == "security-patching" && out["securityOnly"] == true && out["manager"] != "dnf" {
		return nil, errors.New("invalid parameter: securityOnly is only supported with manager dnf")
	}
	return out, nil
}
func validateParam(spec ParamSpec, raw any) (any, error) {
	switch spec.Type {
	case TypeBool:
		b, ok := raw.(bool)
		if !ok {
			return nil, errors.New("expected a boolean")
		}
		return b, nil
	case TypeInt:
		n, ok := toInt(raw)
		if !ok {
			return nil, errors.New("expected an integer")
		}
		if (spec.Min != nil && n < *spec.Min) || (spec.Max != nil && n > *spec.Max) {
			return nil, errors.New("value is out of range")
		}
		return n, nil
	case TypeString, TypeEnum:
		s, ok := raw.(string)
		if !ok {
			return nil, errors.New("expected a string")
		}
		s, err := validateString(spec, s)
		if err != nil {
			return nil, err
		}
		if spec.Type == TypeEnum && !slices.Contains(spec.Enum, s) {
			return nil, errors.New("value is not one of the allowed options")
		}
		return s, nil
	default:
		return nil, errors.New("unsupported parameter type")
	}
}
func validateString(spec ParamSpec, raw string) (string, error) {
	for _, r := range raw {
		if unicode.IsControl(r) || r == '\n' || r == '\r' {
			return "", errors.New("control characters are not allowed")
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "@") || strings.HasPrefix(trimmed, "-") || strings.Contains(trimmed, "..") {
		return "", errors.New("invalid string value")
	}
	if spec.Pattern != "" && !regexp.MustCompile(spec.Pattern).MatchString(trimmed) {
		return "", errors.New("must match the allowed pattern")
	}
	return trimmed, nil
}
func toInt(raw any) (int, bool) {
	var f float64
	switch v := raw.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		if int64(int(v)) != v {
			return 0, false
		}
		return int(v), true
	case float32:
		f = float64(v)
	case float64:
		f = v
	case json.Number:
		n, err := v.Int64()
		if err != nil || int64(int(n)) != n {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f || f < -(1<<53) || f > (1<<53) {
		return 0, false
	}
	n := int64(f)
	if int64(int(n)) != n {
		return 0, false
	}
	return int(n), true
}
