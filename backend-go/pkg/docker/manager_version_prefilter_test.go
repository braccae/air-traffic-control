package docker

import "testing"

// TestParseVersionJSONPrefilterEscapes covers the Platform.Name and
// Components[].Name Podman checks after json.Unmarshal. The raw-text prefilter
// (IsPodmanVersionJSON) must not see the literal "podman", so the JSON uses a
// unicode escape that only decodes to it after unmarshalling.
func TestParseVersionJSONPrefilterEscapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "platform name unicode escape",
			raw:  `{"Platform":{"Name":"P\u006fdman Engine"},"Version":"5.2.0"}`,
		},
		{
			name: "component name unicode escape",
			raw:  `{"Components":[{"Name":"P\u006fdman Engine","Version":"5.2.0"}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if IsPodmanVersionJSON(tc.raw) {
				t.Fatalf("raw prefilter unexpectedly matched %q; the escape must only decode after unmarshal", tc.raw)
			}
			if valid, version := ParseVersionJSON(tc.raw); valid || version != "" {
				t.Fatalf("ParseVersionJSON(%q) = (%v, %q), want (false, \"\")", tc.raw, valid, version)
			}
		})
	}
}
