package ansqueue

import "testing"

// TestBridgeTaskToLoopbackRouteFromTarget covers the route fallback: when the
// connection block has no Host, the task's TargetHostRoute decides whether a
// loopback bridge is needed.
func TestBridgeTaskToLoopbackRouteFromTarget(t *testing.T) {
	task := Task{TargetHostRoute: "10.0.0.5", Connection: &Connection{}}
	got, stop, err := bridgeTaskToLoopback(task)
	if err != nil {
		t.Fatal(err)
	}
	if stop != nil {
		stop()
		t.Fatal("a non-tailnet route must not open a forwarder")
	}
	if got.TargetHostRoute != task.TargetHostRoute {
		t.Fatalf("task was rewritten for a non-tailnet route: %+v", got)
	}
}

// TestBridgeTaskToLoopbackSkipsNonTailscalePlugins proves a Cloudflare Mesh
// host (whose 100.96.x.x address overlaps Tailscale's CGNAT range) is never
// bridged through tsnet: Mesh installs an OS route that ansible dials directly.
func TestBridgeTaskToLoopbackSkipsNonTailscalePlugins(t *testing.T) {
	task := Task{
		TargetHostRoute: "100.96.1.5",
		Connection:      &Connection{Plugin: "connection/cloudflaremesh", Host: "100.96.1.5"},
	}
	got, stop, err := bridgeTaskToLoopback(task)
	if err != nil {
		t.Fatal(err)
	}
	if stop != nil {
		stop()
		t.Fatal("a Cloudflare Mesh task must not open a tsnet forwarder")
	}
	if got.TargetHostRoute != task.TargetHostRoute || got.Connection.Host != task.Connection.Host {
		t.Fatalf("task was rewritten for a Cloudflare Mesh host: %+v", got)
	}
}

// TestBridgeTaskToLoopbackPortFallbacks covers the ssh-port defaults on the
// bridging path (connection port, then task port, then 22).
func TestBridgeTaskToLoopbackPortFallbacks(t *testing.T) {
	cases := []struct {
		name string
		conn Connection
		task int
	}{
		{name: "task port", conn: Connection{Host: "100.64.0.1"}, task: 2222},
		{name: "default 22", conn: Connection{Host: "100.64.0.1"}},
		{name: "connection port wins", conn: Connection{Host: "100.64.0.1", Port: 2200}, task: 2222},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{TargetHostRoute: tc.conn.Host, TargetSSHPort: tc.task, Connection: &tc.conn}
			_, stop, err := bridgeTaskToLoopback(task)
			if err != nil {
				t.Fatal(err)
			}
			if stop != nil {
				stop()
			}
		})
	}
}
