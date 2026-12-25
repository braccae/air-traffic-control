package nodeapi

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateIPAddress(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"10.0.0.5", "10.0.0.5"},
		{" 192.168.1.10 ", "192.168.1.10"},
		{"2001:db8::1", "2001:db8::1"},
	}
	for _, tc := range valid {
		got, err := validateIPAddress(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("validateIPAddress(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"10.0.0.0/24",
		"10.0.0.1; id",
		"10.0.0.1$(whoami)",
		"10.0.0.1`id`",
		"10.0.0.1 --reload",
		"10.0.0.1\nid",
		"not-an-ip",
	}
	for _, in := range invalid {
		if got, err := validateIPAddress(in); err == nil {
			t.Errorf("validateIPAddress(%q) = %q, want error", in, got)
		}
	}
}

func TestBuildFirewallAddCommandRejectsInjection(t *testing.T) {
	cases := []struct {
		name string
		rule FirewallRuleInput
	}{
		{"policy shell injection semicolon", FirewallRuleInput{Port: "80", Policy: "ACCEPT' ; id #"}},
		{"policy command substitution", FirewallRuleInput{Port: "80", Policy: "$(whoami)"}},
		{"policy backtick injection", FirewallRuleInput{Port: "80", Policy: "`id`"}},
		{"policy newline", FirewallRuleInput{Port: "80", Policy: "DROP\nid"}},
		{"policy unknown value", FirewallRuleInput{Port: "80", Policy: "ALLOW"}},

		{"toaddr semicolon", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.1; id"}},
		{"toaddr command substitution", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.1$(whoami)"}},
		{"toaddr backticks", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.1`id`"}},
		{"toaddr cidr rejected", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.0/24"}},
		{"toaddr newline", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.1\nid"}},

		{"service semicolon", FirewallRuleInput{Service: "http; id"}},
		{"service only metachars", FirewallRuleInput{Service: ";;;"}},
		{"service command substitution", FirewallRuleInput{Service: "$(whoami)"}},
		{"service backticks", FirewallRuleInput{Service: "`id`"}},
		{"service leading dash", FirewallRuleInput{Service: "--add-port=22/tcp"}},
		{"service single quote breakout", FirewallRuleInput{Service: "http' ; id #"}},
		{"service newline", FirewallRuleInput{Service: "http\nid"}},
		{"service too long", FirewallRuleInput{Service: strings.Repeat("a", 65)}},

		{"plain port semicolon", FirewallRuleInput{Port: "80; id"}},
		{"plain port command substitution", FirewallRuleInput{Port: "$(whoami)"}},
		{"plain port backticks", FirewallRuleInput{Port: "`id`"}},
		{"plain port flag injection", FirewallRuleInput{Port: "80 --zone=trusted"}},
		{"plain port newline", FirewallRuleInput{Port: "80\nid"}},

		{"rich port semicolon", FirewallRuleInput{Source: "10.0.0.1", Port: "80; id"}},
		{"rich port single quote breakout", FirewallRuleInput{Source: "10.0.0.1", Port: "80' ; id #"}},
		{"rich port command substitution", FirewallRuleInput{Policy: "DROP", Port: "$(whoami)"}},
		{"rich port backticks", FirewallRuleInput{Policy: "REJECT", Port: "`id`"}},
		{"rich port newline", FirewallRuleInput{Source: "10.0.0.0/24", Port: "80\nid"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if cmd, err := BuildFirewallAddCommand(tc.rule); err == nil {
				t.Errorf("BuildFirewallAddCommand(%+v) succeeded with %q, want error", tc.rule, cmd)
			}
		})
	}
}

func TestBuildFirewallAddCommandAllowsValidHardenedInputs(t *testing.T) {
	cases := []struct {
		name string
		rule FirewallRuleInput
		want string
	}{
		{"lowercase policy", FirewallRuleInput{Port: "443", Policy: " reject "}, `--add-rich-rule='rule family="ipv4" port port="443" protocol="tcp" reject'`},
		{"valid toaddr ipv4", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: " 10.0.0.5 "}, `--add-forward-port=port=8080:proto=tcp:toport=80:toaddr=10.0.0.5`},
		{"valid service with dash and underscore", FirewallRuleInput{Service: "my_svc-1"}, `--add-service=my_svc-1`},
		{"rich rule valid port range", FirewallRuleInput{Source: "10.0.0.0/24", Port: "8000-8080", Policy: "DROP"}, `port port="8000-8080" protocol="tcp" drop`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := BuildFirewallAddCommand(tc.rule)
			if err != nil {
				t.Fatalf("BuildFirewallAddCommand(%+v) error: %v", tc.rule, err)
			}
			if !strings.Contains(cmd, tc.want) {
				t.Errorf("cmd = %q, want substring %q", cmd, tc.want)
			}
		})
	}
}

func TestBuildFirewallDeleteCommandRejectsInjection(t *testing.T) {
	b64 := func(s string) string { return "rich:" + base64.StdEncoding.EncodeToString([]byte(s)) }

	cases := []struct {
		name string
		in   FirewallDeleteInput
	}{
		{"raw rule nul byte", FirewallDeleteInput{RawRule: "rule family=\"ipv4\" accept\x00id"}},
		{"raw rule newline", FirewallDeleteInput{RawRule: "rule family=\"ipv4\" accept\nid"}},
		{"raw rule carriage return", FirewallDeleteInput{RawRule: "rule family=\"ipv4\" accept\rid"}},

		{"rich invalid base64", FirewallDeleteInput{RuleID: "rich:!!!not-base64!!!"}},
		{"rich empty payload", FirewallDeleteInput{RuleID: "rich:"}},
		{"rich whitespace payload", FirewallDeleteInput{RuleID: b64("   \t\n ")}},
		{"rich decoded nul byte", FirewallDeleteInput{RuleID: b64("rule\x00id")}},
		{"rich decoded newline", FirewallDeleteInput{RuleID: b64("rule\nid")}},
		{"rich decoded carriage return", FirewallDeleteInput{RuleID: b64("rule\rid")}},

		{"svc prefix empty", FirewallDeleteInput{RuleID: "svc:"}},
		{"svc prefix leading dash", FirewallDeleteInput{RuleID: "svc:-bad"}},
		{"svc prefix semicolon", FirewallDeleteInput{RuleID: "svc:http; id"}},
		{"svc prefix command substitution", FirewallDeleteInput{RuleID: "svc:$(whoami)"}},
		{"svc prefix backticks", FirewallDeleteInput{RuleID: "svc:`id`"}},
		{"svc prefix newline", FirewallDeleteInput{RuleID: "svc:http\nid"}},

		{"service field leading dash", FirewallDeleteInput{Service: "--remove-all"}},
		{"service field semicolon", FirewallDeleteInput{Service: "http; id"}},
		{"service field single quote", FirewallDeleteInput{Service: "http' ; id #"}},
		{"service field too long", FirewallDeleteInput{Service: strings.Repeat("s", 65)}},

		{"empty delete input", FirewallDeleteInput{}},
		{"whitespace delete input", FirewallDeleteInput{Port: "   ", RuleID: "   "}},
		{"port semicolon", FirewallDeleteInput{Port: "80; id"}},
		{"port command substitution", FirewallDeleteInput{RuleID: "$(whoami)"}},
		{"port backticks", FirewallDeleteInput{RuleID: "`id`"}},
		{"port too many slashes", FirewallDeleteInput{RuleID: "80/tcp/udp"}},
		{"port trailing slash", FirewallDeleteInput{RuleID: "80/"}},
		{"port leading slash", FirewallDeleteInput{RuleID: "/tcp"}},
		{"port out of range", FirewallDeleteInput{RuleID: "65536/tcp"}},
		{"port slash bad proto", FirewallDeleteInput{RuleID: "80/tcp; id"}},
		{"port field bad protocol", FirewallDeleteInput{Port: "80", Protocol: "tcp; id"}},
		{"ruleid bad protocol", FirewallDeleteInput{RuleID: "80", Protocol: "$(whoami)"}},
		{"ruleid newline", FirewallDeleteInput{RuleID: "80\nid"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if cmd, err := BuildFirewallDeleteCommand(tc.in); err == nil {
				t.Errorf("BuildFirewallDeleteCommand(%+v) succeeded with %q, want error", tc.in, cmd)
			}
		})
	}
}

func TestBuildFirewallDeleteCommandEscapesSingleQuotesInRichRules(t *testing.T) {
	payload := `rule family="ipv4" source address="10.0.0.1" accept' ; id #`
	wantQuoted := `--remove-rich-rule='rule family="ipv4" source address="10.0.0.1" accept'\'' ; id #'`

	cmdRaw, err := BuildFirewallDeleteCommand(FirewallDeleteInput{RawRule: payload})
	if err != nil {
		t.Fatalf("RawRule delete failed: %v", err)
	}
	if !strings.Contains(cmdRaw, wantQuoted) {
		t.Errorf("RawRule cmd = %q, want %q", cmdRaw, wantQuoted)
	}

	encoded := base64.StdEncoding.EncodeToString([]byte(payload))
	cmdRich, err := BuildFirewallDeleteCommand(FirewallDeleteInput{RuleID: "rich:" + encoded})
	if err != nil {
		t.Fatalf("rich: delete failed: %v", err)
	}
	if !strings.Contains(cmdRich, wantQuoted) {
		t.Errorf("rich: cmd = %q, want %q", cmdRich, wantQuoted)
	}
}

func TestHandleFirewallDeleteRuleRejectsInvalidRuleID(t *testing.T) {
	ranFirewallCmd := false
	api, _ := newMutationHandlerAPI(t, &stubRunner{runFn: func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
		if strings.Contains(cmd, "firewall-cmd") {
			ranFirewallCmd = true
		}
		return "", nil
	}})

	rec := httptest.NewRecorder()
	api.handleFirewallDeleteRule(rec, httptest.NewRequest(http.MethodDelete, "/", nil), "node-1", "8080/tcp; id")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if ranFirewallCmd {
		t.Error("invalid ruleId must be rejected before executing firewall-cmd")
	}
}
