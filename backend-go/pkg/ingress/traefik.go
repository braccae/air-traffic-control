package ingress

import (
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// TraefikStatic is the subset of Traefik's static configuration that matters
// for ingress discovery.
type TraefikStatic struct {
	EntryPoints []string `json:"entryPoints"`
	DynamicDir  string   `json:"dynamicDir,omitempty"`
}

// ParseTraefikStatic reads entryPoints names and the file provider directory
// from Traefik static YAML. Unknown keys are ignored and malformed YAML is a
// warning, never an error.
func ParseTraefikStatic(path string, data []byte) (TraefikStatic, []string) {
	var raw struct {
		EntryPoints map[string]any `yaml:"entryPoints"`
		Providers   struct {
			File struct {
				Directory string `yaml:"directory"`
			} `yaml:"file"`
		} `yaml:"providers"`
	}
	out := TraefikStatic{EntryPoints: []string{}}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return out, []string{path + ": malformed Traefik static YAML"}
	}
	for name := range raw.EntryPoints {
		out.EntryPoints = append(out.EntryPoints, name)
	}
	out.EntryPoints = NormalizeStrings(out.EntryPoints)
	out.DynamicDir = strings.TrimSpace(raw.Providers.File.Directory)
	return out, []string{}
}

// ParseTraefikDynamic reads http.routers (rule, tls, service) and the
// referenced http.services load-balancer server URLs from Traefik dynamic YAML.
// Unknown keys are ignored; malformed YAML is a warning.
func ParseTraefikDynamic(path string, data []byte) ([]Route, []string) {
	var raw struct {
		HTTP struct {
			Routers map[string]struct {
				Rule    string `yaml:"rule"`
				Service string `yaml:"service"`
				TLS     any    `yaml:"tls"`
			} `yaml:"routers"`
			Services map[string]struct {
				LoadBalancer struct {
					Servers []struct {
						URL string `yaml:"url"`
					} `yaml:"servers"`
				} `yaml:"loadBalancer"`
			} `yaml:"services"`
		} `yaml:"http"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return []Route{}, []string{path + ": malformed Traefik dynamic YAML"}
	}

	names := make([]string, 0, len(raw.HTTP.Routers))
	for name := range raw.HTTP.Routers {
		names = append(names, name)
	}
	sort.Strings(names)

	routes := make([]Route, 0, len(names))
	for _, name := range names {
		router := raw.HTTP.Routers[name]
		route := Route{
			Proxy:      "traefik",
			SourceFile: path,
			Hosts:      traefikHosts(router.Rule),
			TLS:        router.TLS != nil,
		}
		if service, ok := raw.HTTP.Services[router.Service]; ok {
			urls := make([]string, 0, len(service.LoadBalancer.Servers))
			for _, server := range service.LoadBalancer.Servers {
				if url := strings.TrimSpace(server.URL); url != "" {
					urls = append(urls, url)
				}
			}
			route.Upstream = strings.Join(urls, ", ")
		}
		routes = append(routes, route)
	}
	return SortRoutes(routes), []string{}
}

var traefikHostRule = regexp.MustCompile(`Host\(([^)]*)\)`)

// traefikHosts extracts every hostname from `Host(...)` matchers, accepting
// backtick, single and double quoted arguments and comma-separated lists.
func traefikHosts(rule string) []string {
	hosts := []string{}
	for _, match := range traefikHostRule.FindAllStringSubmatch(rule, -1) {
		for _, part := range strings.Split(match[1], ",") {
			host := strings.Trim(strings.TrimSpace(part), "`\"'")
			if host != "" {
				hosts = append(hosts, host)
			}
		}
	}
	return NormalizeStrings(hosts)
}
