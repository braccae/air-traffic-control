package systemd_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/systemd"
)

// lockedRunner is safe for concurrent use so the package's exported reads can
// be exercised from many goroutines under -race.
type lockedRunner struct {
	mu  sync.Mutex
	got []string
}

func (r *lockedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.mu.Lock()
	r.got = append(r.got, cmd)
	r.mu.Unlock()

	switch {
	case strings.Contains(cmd, "list-units"):
		return `[{"unit":"sshd.service","load":"loaded","active":"active","sub":"running","description":"OpenSSH Daemon"}]`, nil
	case strings.Contains(cmd, "list-unit-files"):
		return `[{"unit_file":"sshd.service","state":"enabled","preset":null}]`, nil
	case strings.Contains(cmd, "journalctl"):
		return `{"__REALTIME_TIMESTAMP":"1792480000123456","PRIORITY":"6","MESSAGE":"ok"}`, nil
	case strings.Contains(cmd, "id -nu"):
		return "1000 developer\n", nil
	default: // systemctl show
		return "Id=sshd.service\nLoadState=loaded\nActiveState=active\n", nil
	}
}

func TestConcurrentReadsAreRaceFree(t *testing.T) {
	r := &lockedRunner{}
	ctx := context.Background()

	const workers = 8
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if units, err := systemd.ListUnits(ctx, r, systemd.ScopeSystem); err != nil || len(units) != 1 {
				t.Errorf("ListUnits = (%d units, %v)", len(units), err)
			}
			if state, err := systemd.ShowUnit(ctx, r, systemd.ScopeSystem, "sshd"); err != nil || state.Unit != "sshd.service" {
				t.Errorf("ShowUnit = (%+v, %v)", state, err)
			}
			if entries, err := systemd.Journal(ctx, r, systemd.ScopeSystem, systemd.JournalOptions{Lines: 10}); err != nil || len(entries) != 1 {
				t.Errorf("Journal = (%d entries, %v)", len(entries), err)
			}
			if managers, err := systemd.ListUserManagers(ctx, r); err != nil || len(managers) != 1 {
				t.Errorf("ListUserManagers = (%+v, %v)", managers, err)
			}
		}()
	}
	wg.Wait()

	r.mu.Lock()
	calls := len(r.got)
	r.mu.Unlock()
	if want := workers * 5; calls != want {
		t.Errorf("runner saw %d commands, want %d", calls, want)
	}
}
