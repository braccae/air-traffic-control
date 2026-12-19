package hostcache

import (
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// withExhaustedFileDescriptors runs fn while the process cannot open a new
// file descriptor, then restores the previous state. It lowers the soft
// RLIMIT_NOFILE (a per-process limit any user may lower and raise again) and
// opens /dev/null until the kernel answers EMFILE. Nothing is mocked: the
// helpers under test really do see their os.ReadFile calls fail.
func withExhaustedFileDescriptors(t *testing.T, fn func()) {
	t.Helper()

	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
		t.Fatalf("getrlimit(RLIMIT_NOFILE): %v", err)
	}
	restore := func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original) }
	t.Cleanup(restore)

	lowered := original
	lowered.Cur = 64
	if lowered.Max < lowered.Cur {
		lowered.Cur = lowered.Max
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		t.Fatalf("setrlimit(RLIMIT_NOFILE): %v", err)
	}

	var held []*os.File
	defer func() {
		for _, f := range held {
			_ = f.Close()
		}
		restore()
	}()
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		held = append(held, f)
	}

	fn()
}

// TestDetectFallsBackWhenSourcesAreUnreadable covers the error branches of the
// local-introspection helpers: when /etc/os-release and /proc cannot be opened,
// each helper must return its documented fallback (empty OS name, generic CPU
// label, 1 GiB, "unknown" uptime) and DetectLocalhost must still produce a
// usable localhost record instead of partial data or a panic.
func TestDetectFallsBackWhenSourcesAreUnreadable(t *testing.T) {
	withExhaustedFileDescriptors(t, func() {
		if got := osReleasePrettyName(); got != "" {
			t.Errorf("osReleasePrettyName() with unreadable sources = %q, want empty", got)
		}
		if got := detectCpuModel(); !strings.Contains(got, runtime.GOARCH) {
			t.Errorf("detectCpuModel() with unreadable /proc/cpuinfo = %q, want fallback containing %q", got, runtime.GOARCH)
		}
		if got := detectRamGiB(); got != 1 {
			t.Errorf("detectRamGiB() with unreadable /proc/meminfo = %d, want 1", got)
		}
		if got := detectUptime(); got != "unknown" {
			t.Errorf("detectUptime() with unreadable /proc/uptime = %q, want %q", got, "unknown")
		}

		rec := DetectLocalhost()
		if rec.ID != "localhost" || rec.Name == "" || rec.Status != "online" {
			t.Errorf("DetectLocalhost() with unreadable sources = %+v, want a usable localhost record", rec)
		}
	})
}
