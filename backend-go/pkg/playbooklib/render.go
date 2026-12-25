package playbooklib

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"regexp"
)

type QueueStager interface {
	StageTask(ctx context.Context, req StageRequest) (StageReceipt, error)
}

type StageRequest struct {
	JobID      string         `json:"jobId"`
	JobName    string         `json:"jobName,omitempty"`
	TargetHost string         `json:"targetHost"`
	CheckMode  bool           `json:"checkMode"`
	Params     map[string]any `json:"params,omitempty"`
	YAML       string         `json:"yaml,omitempty"`
}

type StageReceipt struct {
	Staged     bool   `json:"staged"`
	TaskID     string `json:"taskId,omitempty"`
	JobID      string `json:"jobId,omitempty"`
	TargetHost string `json:"targetHost,omitempty"`
	CheckMode  bool   `json:"checkMode,omitempty"`
	Message    string `json:"message,omitempty"`
}

type RenderRequest struct {
	TargetHost string         `json:"targetHost"`
	CheckMode  bool           `json:"checkMode"`
	Params     map[string]any `json:"params"`
}

type RenderResult struct {
	ID         string `json:"id"`
	TargetHost string `json:"targetHost"`
	CheckMode  bool   `json:"checkMode"`
	YAML       string `json:"yaml"`
}

var safeHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func ValidateHostname(host string) (string, error) {
	if len(host) < 1 || len(host) > 253 || !safeHostPattern.MatchString(host) {
		return "", errors.New("invalid target hostname")
	}
	return host, nil
}
func commandStep(name string, argv ...string) playbookTask {
	return playbookTask{Name: name, Module: map[string]any{"ansible.builtin.command": map[string]any{"argv": argv}}}
}
func moduleStep(name, module string, args map[string]any) playbookTask {
	return playbookTask{Name: name, Module: map[string]any{module: args}}
}
func readOnlyStep(name string, argv ...string) playbookTask {
	step := commandStep(name, argv...)
	step.ChangedWhen = false
	step.FailedWhen = false
	return step
}

type playbookTask struct {
	Name        string         `yaml:"name"`
	CheckMode   *bool          `yaml:"check_mode,omitempty"`
	ChangedWhen any            `yaml:"changed_when,omitempty"`
	FailedWhen  any            `yaml:"failed_when,omitempty"`
	Module      map[string]any `yaml:",inline"`
}
type playbookPlay struct {
	Name        string         `yaml:"name"`
	Hosts       string         `yaml:"hosts"`
	GatherFacts bool           `yaml:"gather_facts"`
	Become      bool           `yaml:"become,omitempty"`
	Tasks       []playbookTask `yaml:"tasks"`
}

func buildSteps(jobID string, p map[string]any) ([]playbookTask, error) {
	switch jobID {
	case "security-patching":
		manager, securityOnly := p["manager"].(string), p["securityOnly"].(bool)
		switch manager {
		case "apt":
			upgrade := "dist"
			if securityOnly {
				upgrade = "safe"
			}
			return []playbookTask{moduleStep("Apply apt updates", "ansible.builtin.apt", map[string]any{
				"upgrade": upgrade, "update_cache": true})}, nil
		case "dnf":
			args := map[string]any{"name": "*", "state": "latest"}
			if securityOnly {
				args["security"] = true
			}
			return []playbookTask{moduleStep("Apply dnf updates", "ansible.builtin.dnf", args)}, nil
		case "apk":
			return []playbookTask{commandStep("Apply apk updates", "apk", "upgrade", "--no-cache")}, nil
		}
	case "container-prune":
		runtime, hours := p["runtime"].(string), p["olderThanHours"].(int)
		return []playbookTask{commandStep("Prune unused "+runtime+" resources",
			runtime, "system", "prune", "-f", "--filter", fmt.Sprintf("until=%dh", hours))}, nil
	case "journal-vacuum":
		days, size := p["retentionDays"].(int), p["maxSizeMB"].(int)
		return []playbookTask{
			commandStep("Vacuum journal by age", "journalctl", fmt.Sprintf("--vacuum-time=%dd", days)),
			commandStep("Vacuum journal by size", "journalctl", fmt.Sprintf("--vacuum-size=%dM", size)),
		}, nil
	case "ntp-sync":
		service, checkOnly := p["service"].(string), p["checkOnly"].(bool)
		if checkOnly {
			return []playbookTask{readOnlyStep("Check NTP synchronization", "timedatectl", "show", "--property=NTPSynchronized")}, nil
		}
		return []playbookTask{moduleStep("Restart "+service, "ansible.builtin.systemd", map[string]any{
			"name": service, "state": "restarted", "enabled": true})}, nil
	case "firewall-audit":
		backend := p["backend"].(string)
		commands := map[string][]string{
			"firewalld": {"firewall-cmd", "--list-all"},
			"nftables":  {"nft", "list", "ruleset"},
			"ufw":       {"ufw", "status", "verbose"},
			"iptables":  {"iptables", "-S"},
		}
		return []playbookTask{readOnlyStep("Audit "+backend+" rules", commands[backend]...)}, nil
	case "disk-health-check":
		device, testType := p["device"].(string), p["test"].(string)
		return []playbookTask{
			readOnlyStep("Inspect disk health", "smartctl", "-H", device),
			readOnlyStep("Run "+testType+" SMART self-test", "smartctl", "-t", testType, device),
		}, nil
	}
	return nil, errors.New("playbook job has no renderer")
}

func Render(jobID string, req RenderRequest) (RenderResult, error) {
	job, ok := GetJob(jobID)
	if !ok {
		return RenderResult{}, errors.New("playbook job not found")
	}
	result, _, err := renderJob(job, req)
	return result, err
}
func renderJob(job Job, req RenderRequest) (RenderResult, map[string]any, error) {
	host, err := ValidateHostname(req.TargetHost)
	if err != nil {
		return RenderResult{}, nil, err
	}
	values, err := ValidateParams(job, req.Params)
	if err != nil {
		return RenderResult{}, nil, err
	}
	steps, err := buildSteps(job.ID, values)
	if err != nil {
		return RenderResult{}, nil, err
	}
	var checkMode *bool
	if req.CheckMode {
		enabled := true
		checkMode = &enabled
	}
	for i := range steps {
		steps[i].CheckMode = checkMode
	}
	play := playbookPlay{
		Name: fmt.Sprintf("%s: %s", job.Name, host), Hosts: host,
		GatherFacts: false, Become: true, Tasks: steps,
	}
	var body bytes.Buffer
	encoder := yaml.NewEncoder(&body)
	encoder.SetIndent(2)
	if err := encoder.Encode([]playbookPlay{play}); err != nil {
		return RenderResult{}, nil, fmt.Errorf("render playbook: %w", err)
	}
	_ = encoder.Close()
	header := fmt.Sprintf(
		"# Generated by ATC Playbook Library job %s (%s risk).\n"+
			"# Review before running: ATC only stages this playbook in the mutation queue and never executes it directly.\n"+
			"---\n", job.ID, job.RiskLevel)
	return RenderResult{ID: job.ID, TargetHost: host, CheckMode: req.CheckMode, YAML: header + body.String()}, values, nil
}
