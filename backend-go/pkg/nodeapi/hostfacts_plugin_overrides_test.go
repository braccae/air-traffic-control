package nodeapi

import (
	"reflect"
	"testing"
)

// TestHostFactsFromNodeCarriesPluginOverrides asserts that WinRM settings kept
// in pluginOverrides reach the probe host facts, as they already do on the
// plugin read path via plugin.buildHostFacts.
func TestHostFactsFromNodeCarriesPluginOverrides(t *testing.T) {
	node := mustNodeObject(t, `{
		"id": "hwtest-win",
		"nodeType": "windows",
		"ip": "10.8.10.241",
		"winrmPort": 5986,
		"pluginOverrides": {
			"password_env": "ATC_WIN_PASSWORD",
			"winrm_transport": "ntlm",
			"winrm_port": "5985",
			"ignored_number": 42,
			"ignored_null": null,
			"": "empty key"
		}
	}`)
	facts := hostFactsFromNode(node)

	if got := facts.Overrides["password_env"]; got != "ATC_WIN_PASSWORD" {
		t.Errorf("password_env = %q, want ATC_WIN_PASSWORD", got)
	}
	if got := facts.Overrides["winrm_transport"]; got != "ntlm" {
		t.Errorf("winrm_transport = %q, want ntlm", got)
	}
	// The explicit winrmPort field still wins over the map value.
	if got := facts.Overrides["winrm_port"]; got != "5986" {
		t.Errorf("winrm_port = %q, want 5986 from the explicit field", got)
	}
	for _, key := range []string{"ignored_number", "ignored_null", ""} {
		if _, ok := facts.Overrides[key]; ok {
			t.Errorf("override %q should have been ignored, got %q", key, facts.Overrides[key])
		}
	}
}

// TestHostFactsFromNodeExplicitFieldsWinOverPluginOverrides asserts that the
// typed node fields keep precedence over the same keys in pluginOverrides.
func TestHostFactsFromNodeExplicitFieldsWinOverPluginOverrides(t *testing.T) {
	node := mustNodeObject(t, `{
		"id": "n1",
		"nodeType": "linux",
		"port": 2222,
		"sshUser": "apps",
		"vaultSecretId": "vault/host",
		"authMethod": "kerberos",
		"connectionProtocol": "ssh",
		"pluginOverrides": {
			"port": "1234",
			"user": "root",
			"vaultSecretId": "vault/other",
			"authMethod": "password",
			"connection_protocol": "winrm"
		}
	}`)
	facts := hostFactsFromNode(node)

	want := map[string]string{
		"user":                "apps",
		"vaultSecretId":       "vault/host",
		"authMethod":          "kerberos",
		"port":                "2222",
		"connection_protocol": "ssh",
	}
	if !reflect.DeepEqual(facts.Overrides, want) {
		t.Errorf("Overrides = %#v, want %#v", facts.Overrides, want)
	}
}

// TestHostFactsFromNodeWithoutPluginOverrides asserts the produced map is
// unchanged for nodes that carry no overrides object (absent, null or invalid).
func TestHostFactsFromNodeWithoutPluginOverrides(t *testing.T) {
	want := map[string]string{
		"user":                "apps",
		"vaultSecretId":       "vault/host",
		"authMethod":          "kerberos",
		"port":                "5986",
		"winrm_port":          "5986",
		"connection_protocol": "winrm",
	}
	cases := map[string]string{
		"absent":  `{"id":"n1","winrmPort":5986,"sshUser":"apps","vaultSecretId":"vault/host","authMethod":"kerberos","connectionProtocol":"winrm"}`,
		"null":    `{"id":"n1","winrmPort":5986,"sshUser":"apps","vaultSecretId":"vault/host","authMethod":"kerberos","connectionProtocol":"winrm","pluginOverrides":null}`,
		"invalid": `{"id":"n1","winrmPort":5986,"sshUser":"apps","vaultSecretId":"vault/host","authMethod":"kerberos","connectionProtocol":"winrm","pluginOverrides":"not-an-object"}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			facts := hostFactsFromNode(mustNodeObject(t, doc))
			if !reflect.DeepEqual(facts.Overrides, want) {
				t.Errorf("Overrides = %#v, want %#v", facts.Overrides, want)
			}
		})
	}
}
