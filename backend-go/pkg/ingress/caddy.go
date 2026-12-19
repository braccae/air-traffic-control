package ingress

import (
	"strings"
)

// ParseCaddyfile extracts one Route per site block from a Caddyfile. Site
// addresses accumulate on the lines before `{` (schemes are stripped, several
// addresses are kept), and inside the block reverse_proxy, root, file_server
// and tls are recorded. `tls internal` marks TLS without a cert path, `tls
// <cert> <key>` records the certificate path, and `import` arguments are
// tolerated without expansion.
//
// Malformed input is reported as a warning: an unclosed block is still emitted
// with what was parsed so far.
func ParseCaddyfile(path, text string) ([]Route, []string) {
	routes := []Route{}
	warnings := []string{}
	var addresses []string
	var route *Route
	depth := 0
	globalDepth := 0

	finalize := func(unclosed bool) {
		if route == nil {
			return
		}
		route.Hosts = NormalizeStrings(cleanCaddyAddresses(addresses))
		if !route.TLS {
			route.TLS = caddyAutoTLS(addresses)
		}
		routes = append(routes, *route)
		if unclosed {
			warnings = append(warnings, path+": unclosed site block")
		}
		route = nil
		addresses = nil
		depth = 0
	}

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(stripComment(line))
		if trimmed == "" {
			continue
		}

		if route == nil {
			if globalDepth > 0 {
				globalDepth += braceDelta(trimmed)
				continue
			}
			if len(addresses) == 0 && strings.HasPrefix(trimmed, "{") {
				// Global options block: not a site, skip to its closing brace.
				globalDepth = braceDelta(trimmed)
				continue
			}

			open := strings.IndexByte(trimmed, '{')
			if open < 0 {
				addresses = append(addresses, caddyFields(trimmed)...)
				continue
			}
			addresses = append(addresses, caddyFields(trimmed[:open])...)
			route = &Route{Proxy: "caddy", SourceFile: path, Hosts: []string{}}
			depth = 1 + braceDelta(trimmed[open+1:])
			if depth <= 0 {
				finalize(false)
			}
			continue
		}

		if depth == 1 {
			parseCaddyDirective(route, caddyFields(trimmed))
		}
		depth += braceDelta(trimmed)
		if depth <= 0 {
			finalize(false)
		}
	}
	finalize(route != nil)
	return SortRoutes(routes), warnings
}

func parseCaddyDirective(route *Route, fields []string) {
	if len(fields) == 0 {
		return
	}
	args := fields[1:]
	switch fields[0] {
	case "reverse_proxy":
		route.Upstream = strings.Join(skipCaddyMatchers(args), " ")
	case "root":
		if len(args) > 0 {
			route.Root = args[len(args)-1]
		}
	case "file_server":
		route.FileServer = true
	case "tls":
		route.TLS = true
		if len(args) >= 2 && isCertPath(args[0]) {
			route.CertPath = args[0]
		}
	case "import":
		// Imported snippets are tolerated but not expanded here: the
		// collector only reads files inside its allowlist.
	}
}

// skipCaddyMatchers drops the `*` and `@name` matcher arguments that may
// precede a directive's real arguments.
func skipCaddyMatchers(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "*" || strings.HasPrefix(arg, "@") {
			continue
		}
		out = append(out, arg)
	}
	return out
}

// caddyFields splits a line on whitespace while keeping quoted strings intact
// and splitting comma-separated site addresses.
func caddyFields(line string) []string {
	fields := []string{}
	var word strings.Builder
	var quote byte
	flush := func() {
		if word.Len() == 0 {
			return
		}
		for _, part := range strings.Split(word.String(), ",") {
			if part = strings.TrimSpace(part); part != "" {
				fields = append(fields, part)
			}
		}
		word.Reset()
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case ' ', '\t':
			flush()
		default:
			word.WriteByte(c)
		}
	}
	flush()
	return fields
}

func cleanCaddyAddresses(addresses []string) []string {
	out := make([]string, 0, len(addresses))
	for _, a := range addresses {
		a = strings.TrimPrefix(strings.TrimPrefix(a, "https://"), "http://")
		if a = strings.TrimSuffix(a, "/"); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// caddyAutoTLS mirrors Caddy's automatic HTTPS: a site address with a
// hostname (anything but a bare port) gets TLS unless it opted out with an
// explicit http:// scheme.
func caddyAutoTLS(addresses []string) bool {
	for _, a := range addresses {
		if strings.HasPrefix(strings.ToLower(a), "http://") {
			continue
		}
		host := a
		host = strings.TrimPrefix(host, "https://")
		host = strings.TrimPrefix(host, "http://")
		if i := strings.IndexByte(host, '/'); i >= 0 {
			host = host[:i]
		}
		if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
			host = host[:i]
		}
		if host != "" {
			return true
		}
	}
	return false
}

// stripComment removes a `#` comment that is outside a quoted string.
func stripComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '#':
			return line[:i]
		}
	}
	return line
}

// braceDelta counts block-opening minus block-closing braces outside quotes.
func braceDelta(line string) int {
	delta := 0
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '{':
			delta++
		case '}':
			delta--
		}
	}
	return delta
}

func isCertPath(path string) bool {
	lower := strings.ToLower(path)
	for _, ext := range []string{".pem", ".crt", ".cer"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}
