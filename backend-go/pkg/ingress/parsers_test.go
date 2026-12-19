package ingress

import (
	"strings"
	"testing"
)

const nginxConf = `
# global comment
events {}
http {
    include mime.types;
    include conf.d/*.conf;
    server {
        listen 80;
        server_name example.com;
        return 301 https://$host$request_uri;
    }
    server {
        listen 443 ssl http2;
        server_name www.example.com example.com;
        ssl_certificate /etc/letsencrypt/live/example/fullchain.pem;
        root "/var/www/html";  # quoted value
        location /api/ {
            proxy_pass http://127.0.0.1:8080;
        }
    }
}
`

func TestParseNginxServerBlocks(t *testing.T) {
	routes, warnings := ParseNginx("/etc/nginx/nginx.conf", nginxConf)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	if len(routes) != 2 {
		t.Fatalf("routes = %+v, want 2 server blocks", routes)
	}

	var tls *Route
	for i := range routes {
		if routes[i].TLS {
			tls = &routes[i]
		}
	}
	if tls == nil {
		t.Fatalf("no TLS route in %+v", routes)
	}
	if strings.Join(tls.Hosts, ",") != "example.com,www.example.com" {
		t.Errorf("hosts = %v", tls.Hosts)
	}
	if tls.CertPath != "/etc/letsencrypt/live/example/fullchain.pem" || tls.Root != "/var/www/html" {
		t.Errorf("route = %+v", tls)
	}
	if tls.Upstream != "http://127.0.0.1:8080" {
		t.Errorf("upstream = %q, want the nested location proxy_pass", tls.Upstream)
	}
	if tls.SourceFile != "/etc/nginx/nginx.conf" || tls.Proxy != "nginx" {
		t.Errorf("source = %q proxy = %q", tls.SourceFile, tls.Proxy)
	}
}

func TestIncludes(t *testing.T) {
	got := Includes(nginxConf)
	if len(got) != 2 || got[0] != "conf.d/*.conf" || got[1] != "mime.types" {
		t.Fatalf("Includes = %v", got)
	}
	if got := Includes("server { listen 80; }"); len(got) != 0 {
		t.Fatalf("Includes without include = %v", got)
	}
}

func TestParseNginxMalformed(t *testing.T) {
	// Missing semicolons, an unterminated block, stray punctuation: never panic.
	routes, _ := ParseNginx("broken.conf", `server { server_name broken.example.com; location / { proxy_pass http://x;`)
	if len(routes) != 1 || routes[0].Hosts[0] != "broken.example.com" {
		t.Fatalf("routes = %+v", routes)
	}
	if routes, _ := ParseNginx("empty.conf", ""); len(routes) != 0 {
		t.Fatalf("empty config routes = %+v", routes)
	}
}

const caddyfile = `
{
    email admin@example.com
}

example.com, www.example.com {
    root * /var/www
    file_server
}

https://api.example.com:8443 {
    reverse_proxy localhost:9000
    tls internal
}

http://plain.example.com {
    reverse_proxy 10.0.0.5:80
}
`

func TestParseCaddyfileSites(t *testing.T) {
	routes, warnings := ParseCaddyfile("/etc/caddy/Caddyfile", caddyfile)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	if len(routes) != 3 {
		t.Fatalf("routes = %+v, want 3 site blocks (global options skipped)", routes)
	}

	byHost := map[string]Route{}
	for _, r := range routes {
		for _, h := range r.Hosts {
			byHost[h] = r
		}
	}

	static := byHost["example.com"]
	if !static.TLS || static.Root != "/var/www" || !static.FileServer {
		t.Errorf("static site = %+v, want automatic TLS, root and file_server", static)
	}
	if _, ok := byHost["www.example.com"]; !ok {
		t.Errorf("second address on the same line missing: %+v", byHost)
	}

	api := byHost["api.example.com:8443"]
	if api.Upstream != "localhost:9000" || !api.TLS || api.CertPath != "" {
		t.Errorf("api site = %+v, want reverse_proxy and tls internal", api)
	}

	plain := byHost["plain.example.com"]
	if plain.TLS {
		t.Errorf("http:// site must not be marked TLS: %+v", plain)
	}
}

func TestParseCaddyfileUnclosedBlock(t *testing.T) {
	routes, warnings := ParseCaddyfile("Caddyfile", "example.com {\n reverse_proxy localhost:8080\n")
	if len(routes) != 1 || routes[0].Upstream != "localhost:8080" {
		t.Fatalf("routes = %+v", routes)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "unclosed site block") {
		t.Fatalf("warnings = %v", warnings)
	}
}

const traefikStatic = `
entryPoints:
  web:
    address: ":80"
  websecure:
    address: ":443"
providers:
  file:
    directory: /etc/traefik/dynamic
`

const traefikDynamic = `
http:
  routers:
    app:
      rule: "Host(` + "`app.example.com`" + `) || Host(` + "`www.example.com`" + `)"
      service: app-svc
      tls: {}
    plain:
      rule: 'Host("plain.example.com")'
      service: missing
  services:
    app-svc:
      loadBalancer:
        servers:
          - url: "http://10.0.0.5:8080"
`

func TestParseTraefikStatic(t *testing.T) {
	static, warnings := ParseTraefikStatic("traefik.yml", []byte(traefikStatic))
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	if strings.Join(static.EntryPoints, ",") != "web,websecure" || static.DynamicDir != "/etc/traefik/dynamic" {
		t.Fatalf("static = %+v", static)
	}

	if _, warnings := ParseTraefikStatic("broken.yml", []byte("entryPoints: [not a map")); len(warnings) != 1 {
		t.Fatalf("malformed YAML warnings = %v", warnings)
	}
}

func TestParseTraefikDynamic(t *testing.T) {
	routes, warnings := ParseTraefikDynamic("dynamic.yml", []byte(traefikDynamic))
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	if len(routes) != 2 {
		t.Fatalf("routes = %+v, want 2", routes)
	}
	if routes[0].Hosts[0] != "app.example.com" || routes[0].Upstream != "http://10.0.0.5:8080" || !routes[0].TLS {
		t.Errorf("app route = %+v", routes[0])
	}
	if routes[1].Upstream != "" || routes[1].TLS {
		t.Errorf("plain route = %+v, want no service URL and no TLS", routes[1])
	}

	if _, warnings := ParseTraefikDynamic("broken.yml", []byte("http: [")); len(warnings) != 1 {
		t.Fatalf("malformed YAML warnings = %v", warnings)
	}
}
