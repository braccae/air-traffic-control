package hostcache

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
)

// openInvalidationStore opens a real, file-backed SQLite store in a temp
// directory. Each test gets its own database file, so nothing touches the
// shared data/hosts-cache.sqlite and no test depends on another's rows.
func openInvalidationStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// seedHostCacheRows writes one telemetry row, one container row and the given
// host_section_cache rows for hostID through the store's public API, using the
// exact tables and columns from schema.go.
func seedHostCacheRows(t *testing.T, store *Store, hostID string, sections ...string) {
	t.Helper()
	if err := store.UpsertHostTelemetry(hostID, json.RawMessage(`{"cpu":1.5}`)); err != nil {
		t.Fatalf("seed telemetry %s: %v", hostID, err)
	}
	if err := store.UpsertHostContainers(hostID, ContainersUpdate{
		ProbedUsersJSON:    json.RawMessage(`[{"user":"core"}]`),
		IdentitiesJSON:     json.RawMessage(`[]`),
		RootContainersJSON: json.RawMessage(`[]`),
	}); err != nil {
		t.Fatalf("seed containers %s: %v", hostID, err)
	}
	for _, section := range sections {
		if err := store.UpsertHostSection(hostID, section, json.RawMessage(`{"seeded":true}`)); err != nil {
			t.Fatalf("seed section %s/%s: %v", hostID, section, err)
		}
	}
}

// countRows runs a COUNT query against the store's own SQL handle.
func countRows(t *testing.T, store *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := store.SQLDB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count rows (%s): %v", query, err)
	}
	return n
}

// requireRowCount asserts that query returns the expected COUNT.
func requireRowCount(t *testing.T, store *Store, query string, want int, args ...any) {
	t.Helper()
	if got := countRows(t, store, query, args...); got != want {
		t.Fatalf("row count for %q = %d, want %d", query, got, want)
	}
}

func TestDeleteHostContainerCache(t *testing.T) {
	t.Run("empty host id is a no-op", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a")

		if err := store.DeleteHostContainerCache(""); err != nil {
			t.Fatalf(`DeleteHostContainerCache("") = %v, want nil`, err)
		}
		requireRowCount(t, store, `SELECT COUNT(*) FROM host_containers_cache WHERE host_id = ?`, 1, "node-a")
	})

	t.Run("deletes only the targeted host", func(t *testing.T) {
		store := openInvalidationStore(t)
		for _, hostID := range []string{"node-a", "node-b"} {
			seedHostCacheRows(t, store, hostID)
		}

		if err := store.DeleteHostContainerCache("node-a"); err != nil {
			t.Fatalf("DeleteHostContainerCache(node-a): %v", err)
		}
		if _, ok, err := store.GetHostContainers("node-a"); err != nil || ok {
			t.Fatalf("node-a containers after delete: ok=%v err=%v, want absent", ok, err)
		}
		if _, ok, err := store.GetHostContainers("node-b"); err != nil || !ok {
			t.Fatalf("node-b containers must survive: ok=%v err=%v", ok, err)
		}
	})

	t.Run("unknown host returns nil", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a")

		if err := store.DeleteHostContainerCache("node-missing"); err != nil {
			t.Fatalf("DeleteHostContainerCache(node-missing) = %v, want nil", err)
		}
		requireRowCount(t, store, `SELECT COUNT(*) FROM host_containers_cache WHERE host_id = ?`, 1, "node-a")
	})
}

func TestDeleteHostTelemetry(t *testing.T) {
	t.Run("empty host id is a no-op", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a")

		if err := store.DeleteHostTelemetry(""); err != nil {
			t.Fatalf(`DeleteHostTelemetry("") = %v, want nil`, err)
		}
		requireRowCount(t, store, `SELECT COUNT(*) FROM host_telemetry_cache WHERE host_id = ?`, 1, "node-a")
	})

	t.Run("deletes only the targeted host", func(t *testing.T) {
		store := openInvalidationStore(t)
		for _, hostID := range []string{"node-a", "node-b"} {
			seedHostCacheRows(t, store, hostID)
		}

		if err := store.DeleteHostTelemetry("node-a"); err != nil {
			t.Fatalf("DeleteHostTelemetry(node-a): %v", err)
		}
		if _, ok, err := store.GetHostTelemetry("node-a"); err != nil || ok {
			t.Fatalf("node-a telemetry after delete: ok=%v err=%v, want absent", ok, err)
		}
		if _, ok, err := store.GetHostTelemetry("node-b"); err != nil || !ok {
			t.Fatalf("node-b telemetry must survive: ok=%v err=%v", ok, err)
		}
	})

	t.Run("unknown host returns nil", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a")

		if err := store.DeleteHostTelemetry("node-missing"); err != nil {
			t.Fatalf("DeleteHostTelemetry(node-missing) = %v, want nil", err)
		}
		requireRowCount(t, store, `SELECT COUNT(*) FROM host_telemetry_cache WHERE host_id = ?`, 1, "node-a")
	})
}

func TestDeleteHostSections(t *testing.T) {
	const sectionCount = `SELECT COUNT(*) FROM host_section_cache WHERE host_id = ? AND section = ?`

	t.Run("empty host id is a no-op", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a", "interfaces", "firewall")

		if err := store.DeleteHostSections("", []string{"interfaces"}); err != nil {
			t.Fatalf(`DeleteHostSections("", ...) = %v, want nil`, err)
		}
		requireRowCount(t, store, sectionCount, 1, "node-a", "interfaces")
		requireRowCount(t, store, sectionCount, 1, "node-a", "firewall")
	})

	t.Run("empty section list is a no-op", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a", "interfaces", "firewall")

		for _, sections := range [][]string{nil, {}} {
			if err := store.DeleteHostSections("node-a", sections); err != nil {
				t.Fatalf("DeleteHostSections(node-a, %v) = %v, want nil", sections, err)
			}
		}
		requireRowCount(t, store, `SELECT COUNT(*) FROM host_section_cache WHERE host_id = ?`, 2, "node-a")
	})

	t.Run("deletes only the targeted host and section", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a", "interfaces", "firewall", "disks")
		seedHostCacheRows(t, store, "node-b", "interfaces", "firewall")

		if err := store.DeleteHostSections("node-a", []string{"interfaces"}); err != nil {
			t.Fatalf("DeleteHostSections(node-a, interfaces): %v", err)
		}
		requireRowCount(t, store, sectionCount, 0, "node-a", "interfaces")
		// Other sections of the same host and the same section of another host
		// must be untouched.
		requireRowCount(t, store, sectionCount, 1, "node-a", "firewall")
		requireRowCount(t, store, sectionCount, 1, "node-a", "disks")
		requireRowCount(t, store, sectionCount, 1, "node-b", "interfaces")
		requireRowCount(t, store, sectionCount, 1, "node-b", "firewall")
	})

	t.Run("deletes several sections in one call", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a", "interfaces", "firewall", "disks", "vms")

		if err := store.DeleteHostSections("node-a", []string{"firewall", "disks"}); err != nil {
			t.Fatalf("DeleteHostSections(node-a, [firewall disks]): %v", err)
		}
		requireRowCount(t, store, sectionCount, 0, "node-a", "firewall")
		requireRowCount(t, store, sectionCount, 0, "node-a", "disks")
		requireRowCount(t, store, sectionCount, 1, "node-a", "interfaces")
		requireRowCount(t, store, sectionCount, 1, "node-a", "vms")
	})

	t.Run("unknown host returns nil", func(t *testing.T) {
		store := openInvalidationStore(t)
		seedHostCacheRows(t, store, "node-a", "interfaces")

		if err := store.DeleteHostSections("node-missing", []string{"interfaces"}); err != nil {
			t.Fatalf("DeleteHostSections(node-missing) = %v, want nil", err)
		}
		requireRowCount(t, store, sectionCount, 1, "node-a", "interfaces")
	})
}

func TestOrEmpty(t *testing.T) {
	cases := []struct {
		name string
		in   json.RawMessage
		want string
	}{
		{name: "nil becomes empty array", in: nil, want: "[]"},
		{name: "empty becomes empty array", in: json.RawMessage{}, want: "[]"},
		{name: "array preserved", in: json.RawMessage(`[1,2]`), want: `[1,2]`},
		{name: "object preserved", in: json.RawMessage(`{"a":1}`), want: `{"a":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(orEmpty(tc.in)); got != tc.want {
				t.Fatalf("orEmpty(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRawOrNil(t *testing.T) {
	t.Run("invalid NullString becomes nil", func(t *testing.T) {
		if got := rawOrNil(sql.NullString{}); got != nil {
			t.Fatalf("rawOrNil(invalid) = %q, want nil", got)
		}
	})

	t.Run("valid NullString keeps its bytes", func(t *testing.T) {
		const blob = `[{"id":"x"}]`
		got := rawOrNil(sql.NullString{String: blob, Valid: true})
		if string(got) != blob {
			t.Fatalf("rawOrNil(valid) = %q, want %q", got, blob)
		}
	})
}

func TestBoolToInt(t *testing.T) {
	if got := boolToInt(true); got != 1 {
		t.Fatalf("boolToInt(true) = %d, want 1", got)
	}
	if got := boolToInt(false); got != 0 {
		t.Fatalf("boolToInt(false) = %d, want 0", got)
	}
}

func TestNullable(t *testing.T) {
	if got := nullable(""); got != nil {
		t.Fatalf(`nullable("") = %v, want nil`, got)
	}
	if got := nullable("ssh_key"); got != "ssh_key" {
		t.Fatalf(`nullable("ssh_key") = %v, want "ssh_key"`, got)
	}
}

func TestPrependJSON(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
		item json.RawMessage
		want string
	}{
		{
			name: "prepends to existing array",
			raw:  json.RawMessage(`[2,3]`),
			item: json.RawMessage(`1`),
			want: `[1,2,3]`,
		},
		{
			name: "nil raw becomes single-element array",
			raw:  nil,
			item: json.RawMessage(`{"id":"a"}`),
			want: `[{"id":"a"}]`,
		},
		{
			name: "empty raw becomes single-element array",
			raw:  json.RawMessage{},
			item: json.RawMessage(`"a"`),
			want: `["a"]`,
		},
		{
			name: "invalid JSON is treated as empty array",
			raw:  json.RawMessage(`not-json`),
			item: json.RawMessage(`"a"`),
			want: `["a"]`,
		},
		{
			name: "JSON null is treated as empty array",
			raw:  json.RawMessage(`null`),
			item: json.RawMessage(`7`),
			want: `[7]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := prependJSON(tc.raw, tc.item)
			if err != nil {
				t.Fatalf("prependJSON(%q, %q) error: %v", tc.raw, tc.item, err)
			}
			if string(got) != tc.want {
				t.Fatalf("prependJSON(%q, %q) = %q, want %q", tc.raw, tc.item, got, tc.want)
			}
		})
	}
}
