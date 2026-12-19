package ingress

import (
	"strings"
)

// ParseNginx extracts one Route per `server { ... }` block from nginx
// configuration text. It understands comments, quoted strings and nested
// blocks (http -> server, stream -> server) and records server_name, listen
// (ssl), ssl_certificate, proxy_pass, root and return.
//
// Malformed input never panics: the tokenizer is total and unterminated blocks
// simply end at EOF.
func ParseNginx(path, text string) ([]Route, []string) {
	routes := []Route{}
	var walk func([]nginxDirective)
	walk = func(list []nginxDirective) {
		for _, d := range list {
			if d.name == "server" && d.block != nil {
				routes = append(routes, nginxServerRoute(path, d.block))
			}
			if d.block != nil {
				walk(d.block)
			}
		}
	}
	walk(parseNginxBlock(tokenizeNginx(text)))
	return SortRoutes(routes), []string{}
}

// Includes returns every argument of an nginx `include` directive, sorted and
// deduplicated. Expansion (globs, relative paths, depth) is the caller's job so
// this package never touches the filesystem.
func Includes(text string) []string {
	patterns := []string{}
	var walk func([]nginxDirective)
	walk = func(list []nginxDirective) {
		for _, d := range list {
			if d.name == "include" {
				patterns = append(patterns, d.args...)
			}
			if d.block != nil {
				walk(d.block)
			}
		}
	}
	walk(parseNginxBlock(tokenizeNginx(text)))
	return NormalizeStrings(patterns)
}

type nginxDirective struct {
	name  string
	args  []string
	block []nginxDirective
}

func nginxServerRoute(path string, block []nginxDirective) Route {
	route := Route{Proxy: "nginx", SourceFile: path, Hosts: []string{}}
	var walk func([]nginxDirective)
	walk = func(list []nginxDirective) {
		for _, d := range list {
			switch d.name {
			case "server_name":
				route.Hosts = append(route.Hosts, d.args...)
			case "listen":
				for _, arg := range d.args {
					if arg == "ssl" || strings.HasSuffix(arg, "443") {
						route.TLS = true
					}
				}
			case "ssl_certificate":
				if len(d.args) > 0 {
					route.CertPath = d.args[0]
					route.TLS = true
				}
			case "proxy_pass":
				if len(d.args) > 0 {
					route.Upstream = strings.Join(d.args, " ")
				}
			case "root":
				if len(d.args) > 0 {
					route.Root = d.args[0]
				}
			case "return":
				route.Return = strings.Join(d.args, " ")
			}
			// proxy_pass and root usually live inside location blocks; nested
			// server blocks are not descended into.
			if d.block != nil && d.name != "server" {
				walk(d.block)
			}
		}
	}
	walk(block)
	route.Hosts = NormalizeStrings(route.Hosts)
	return route
}

// tokenizeNginx splits nginx config into words plus the punctuation tokens
// `{`, `}` and `;`. Comments run to end of line, and single/double quoted
// strings become one token with their quotes removed.
func tokenizeNginx(text string) []string {
	tokens := []string{}
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			tokens = append(tokens, word.String())
			word.Reset()
		}
	}

	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			switch {
			case c == '\\' && i+1 < len(text):
				i++
				word.WriteByte(text[i])
			case c == quote:
				quote = 0
			default:
				word.WriteByte(c)
			}
			continue
		}
		switch c {
		case '#':
			flush()
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case '"', '\'':
			quote = c
		case '{', '}', ';':
			flush()
			tokens = append(tokens, string(c))
		case ' ', '\t', '\r', '\n':
			flush()
		default:
			word.WriteByte(c)
		}
	}
	flush()
	return tokens
}

// parseNginxBlock parses directives until the matching `}` (or EOF).
func parseNginxBlock(tokens []string) []nginxDirective {
	out := []nginxDirective{}
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "}" {
			i++
			return out
		}
		if tok == ";" || tok == "{" {
			i++
			continue
		}

		d := nginxDirective{name: tok}
		i++
		closed := false
		for i < len(tokens) && !closed {
			switch t := tokens[i]; t {
			case ";":
				i++
				closed = true
			case "{":
				i++
				d.block = parseNginxBlock(tokens[i:])
				i += blockTokenLen(tokens[i:])
				closed = true
			case "}":
				// Missing `;` before a closing brace: keep the directive and
				// let the caller consume the brace.
				closed = true
			default:
				d.args = append(d.args, t)
				i++
			}
		}
		out = append(out, d)
	}
	return out
}

// blockTokenLen returns how many tokens a nested block consumed, including its
// closing brace. It is a small scanner over the same token stream so the outer
// parser continues exactly after the block.
func blockTokenLen(tokens []string) int {
	depth := 1
	for i, t := range tokens {
		switch t {
		case "{":
			depth++
		case "}":
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(tokens)
}
