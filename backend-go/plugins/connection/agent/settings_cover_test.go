package agent_test

import (
	"testing"
	"time"

	agentconn "air-traffic-control/backend/plugins/connection/agent"
)

// TestSettingsPageMatchesCategorizedPage covers SettingsPage: the legacy
// accessor must return exactly the page embedded in the categorized view.
func TestSettingsPageMatchesCategorizedPage(t *testing.T) {
	p := agentconn.New()
	page := p.SettingsPage()
	categorized := p.CategorizedSettingsPage()
	if page.ID == "" {
		t.Fatal("SettingsPage has no ID")
	}
	if page.ID != categorized.SettingsPage.ID {
		t.Errorf("SettingsPage ID = %q, want %q", page.ID, categorized.SettingsPage.ID)
	}
	if len(page.Fields) != len(categorized.SettingsPage.Fields) {
		t.Errorf("SettingsPage has %d fields, want %d", len(page.Fields), len(categorized.SettingsPage.Fields))
	}
}

// TestAgentEnabledTruthyEnv covers the truthy arm of AgentEnabled's
// environment switch for every accepted spelling, including surrounding
// whitespace and mixed case.
func TestAgentEnabledTruthyEnv(t *testing.T) {
	installSettingsStore(t)
	for _, value := range []string{"1", "true", "YES", " on "} {
		t.Setenv(agentconn.EnvEnabled, value)
		if !agentconn.AgentEnabled() {
			t.Errorf("ATC_AGENT_ENABLED=%q must enable the agent", value)
		}
	}
}

// TestEffectiveServerConfigClampsNonPositiveTTLs covers both TTL clamps: a
// persisted zero or negative value is returned as-is by IntOrDefault and must
// fall back to the documented defaults.
func TestEffectiveServerConfigClampsNonPositiveTTLs(t *testing.T) {
	store := installSettingsStore(t)

	for _, value := range []int{0, -3} {
		if err := store.Save(agentconn.SettingsPageID, map[string]any{
			agentconn.FieldCertificateTTLHours: value,
		}); err != nil {
			t.Fatalf("save certificate TTL %d: %v", value, err)
		}
		if got := agentconn.EffectiveServerConfig().CertificateTTL; got != 24*time.Hour {
			t.Errorf("certificate TTL clamp for %d = %s, want 24h", value, got)
		}
	}

	for _, value := range []int{0, -5} {
		if err := store.Save(agentconn.SettingsPageID, map[string]any{
			agentconn.FieldEnrollmentTokenTTLMinutes: value,
		}); err != nil {
			t.Fatalf("save enrollment token TTL %d: %v", value, err)
		}
		if got := agentconn.EffectiveServerConfig().EnrollmentTokenTTL; got != 60*time.Minute {
			t.Errorf("enrollment token TTL clamp for %d = %s, want 1h", value, got)
		}
	}
}
