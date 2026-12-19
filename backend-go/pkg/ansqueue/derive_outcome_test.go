package ansqueue

import "testing"

func TestDeriveOutcomeExitCodeFallbacks(t *testing.T) {
	_, failed, errText := deriveOutcome(map[string]any{}, 5, "  ")
	if !failed || errText != "Ansible playbook exited with code 5" {
		t.Fatalf("blank stderr = (%v, %q)", failed, errText)
	}

	_, failed, errText = deriveOutcome(map[string]any{}, 5, "kaput")
	if !failed || errText != "kaput" {
		t.Fatalf("stderr = (%v, %q)", failed, errText)
	}

	// A host-level exception wins over the process stderr.
	hostErr := map[string]any{"plays": []any{map[string]any{"tasks": []any{
		map[string]any{"hosts": map[string]any{"h": map[string]any{"failed": true, "exception": "host exploded"}}},
	}}}}
	_, failed, errText = deriveOutcome(hostErr, 4, "process stderr")
	if !failed || errText != "host exploded" {
		t.Fatalf("host error = (%v, %q)", failed, errText)
	}

	// An unreachable host is a failure even without failed=true.
	unreachable := map[string]any{"plays": []any{map[string]any{"tasks": []any{
		map[string]any{"hosts": map[string]any{"h": map[string]any{"unreachable": true, "msg": "no route"}}},
	}}}}
	if _, failed, errText := deriveOutcome(unreachable, 0, ""); !failed || errText != "no route" {
		t.Fatalf("unreachable = (%v, %q)", failed, errText)
	}
}
