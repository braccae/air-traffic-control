package main

import (
	"context"
	"testing"
)

// TestDaemonServicesStop_ToleratesEmptyServices covers the nil-service guards:
// a daemon that started no background services must shut down as a no-op
// instead of dereferencing any of them.
func TestDaemonServicesStop_ToleratesEmptyServices(t *testing.T) {
	var nilServices *daemonServices
	nilServices.Stop(context.Background())

	(&daemonServices{}).Stop(context.Background())
}
