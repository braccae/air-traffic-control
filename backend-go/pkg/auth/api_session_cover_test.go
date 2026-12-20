package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// closedTestDB returns an already-closed handle: every statement on it fails
// with "sql: database is closed", which reaches the exec/query error arms.
func closedTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	return db
}

// nullSessionViewDB replaces auth_sessions with a view that returns one stored
// row but NULL for created_at. Scanning NULL into the int64 timestamp fails
// with a conversion error that is not sql.ErrNoRows.
func nullSessionViewDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testSQLDB(t)
	sess := sampleSession(HashToken("view-token"), time.Unix(1_700_000_000, 0))
	if err := (&SQLSessionStore{DB: db}).CreateSession(context.Background(), sess); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	if _, err := db.Exec(`ALTER TABLE auth_sessions RENAME TO auth_sessions_real`); err != nil {
		t.Fatalf("rename auth_sessions: %v", err)
	}
	if _, err := db.Exec(`CREATE VIEW auth_sessions AS
		SELECT token_hash, username, display_name, email, role, method, subject,
		       NULL AS created_at, expires_at, last_seen_at
		FROM auth_sessions_real`); err != nil {
		t.Fatalf("create auth_sessions view: %v", err)
	}
	return db
}

// nullUserViewDB is the same trick for auth_local_users: one real row, but the
// NOT NULL created_at column reads back as NULL.
func nullUserViewDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testSQLDB(t)
	now := time.Unix(1_700_000_000, 0)
	if err := (&SQLUserStore{DB: db}).UpsertUser(context.Background(), LocalUser{
		Username: "alice", PasswordHash: "hash", Role: RoleViewer,
		DisplayName: "Alice", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := db.Exec(`ALTER TABLE auth_local_users RENAME TO auth_local_users_real`); err != nil {
		t.Fatalf("rename auth_local_users: %v", err)
	}
	if _, err := db.Exec(`CREATE VIEW auth_local_users AS
		SELECT username, password_hash, role, display_name,
		       NULL AS created_at, updated_at
		FROM auth_local_users_real`); err != nil {
		t.Fatalf("create auth_local_users view: %v", err)
	}
	return db
}

// countErrUsers fails CountUsers so the bootstrap count-error arm is reachable.
type countErrUsers struct {
	UserStore
	err error
}

func (s countErrUsers) CountUsers(context.Context) (int, error) { return 0, s.err }

// ---------------------------------------------------------------------------
// api.go
// ---------------------------------------------------------------------------

// TestNewSchemaError covers api.go:79-81: a database whose schema statement
// fails makes New return the EnsureSchema error instead of an API.
func TestNewSchemaError(t *testing.T) {
	api, err := New(Options{DB: closedTestDB(t)})
	if api != nil || err == nil {
		t.Fatalf("New(closed DB) = %v, %v; want nil API and an error", api, err)
	}
	if !strings.Contains(err.Error(), "ensure schema") {
		t.Fatalf("error = %v, want the ensure-schema error", err)
	}
}

// TestNewDerivesSQLStoresFromDB covers api.go:82-87: with a DB and no explicit
// stores, New builds the SQLite-backed session and user stores.
func TestNewDerivesSQLStoresFromDB(t *testing.T) {
	api, err := New(Options{DB: testSQLDB(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, ok := api.sessions.(*SQLSessionStore); !ok {
		t.Fatalf("sessions = %T, want *SQLSessionStore", api.sessions)
	}
	if _, ok := api.users.(*SQLUserStore); !ok {
		t.Fatalf("users = %T, want *SQLUserStore", api.users)
	}
}

// TestLocalLoginEnabledDisabledSetting covers api.go:149-150: the settings
// switch wins even when local users exist.
func TestLocalLoginEnabledDisabledSetting(t *testing.T) {
	env := newCoverEnv(t, func(o *Options) {
		o.Settings = coverSettings(t, map[string]any{"localLoginEnabled": false})
	})
	seedUser(t, env.mem, "alice", RoleAdmin)
	if env.api.LocalLoginEnabled() {
		t.Fatal("LocalLoginEnabled = true with localLoginEnabled=false")
	}
}

// TestBootstrapAvailableRemoteAddress covers api.go:159-160: the first-run
// form is hidden from non-loopback requests.
func TestBootstrapAvailableRemoteAddress(t *testing.T) {
	env := newCoverEnv(t)
	req := httptest.NewRequest(http.MethodGet, "/api/auth/local/bootstrap", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	if env.api.BootstrapAvailable(t.Context(), req) {
		t.Fatal("BootstrapAvailable = true for a remote address")
	}
}

// TestBootstrapFromEnvCountUsersError covers api.go:175-176: a user-store
// failure while counting aborts the bootstrap instead of creating an admin.
func TestBootstrapFromEnvCountUsersError(t *testing.T) {
	t.Setenv(EnvAdminPassword, "a-long-enough-password")
	env := newCoverEnv(t, func(o *Options) {
		o.Users = countErrUsers{UserStore: o.Users, err: errors.New("count boom")}
	})
	err := env.api.BootstrapFromEnv(t.Context())
	if err == nil || !strings.Contains(err.Error(), "count boom") {
		t.Fatalf("BootstrapFromEnv = %v, want the count error", err)
	}
	if n, _ := env.mem.CountUsers(t.Context()); n != 0 {
		t.Fatalf("users = %d after a failed bootstrap", n)
	}
}

// ---------------------------------------------------------------------------
// session.go
// ---------------------------------------------------------------------------

// TestEnsureSchemaExecError covers session.go:140-141.
func TestEnsureSchemaExecError(t *testing.T) {
	err := EnsureSchema(closedTestDB(t))
	if err == nil || !strings.Contains(err.Error(), "ensure schema") {
		t.Fatalf("EnsureSchema(closed DB) = %v, want the ensure-schema error", err)
	}
}

// TestSQLSessionStoreExecErrors covers session.go:156-157, 180-181 and 188-189:
// every session write reports a closed database.
func TestSQLSessionStoreExecErrors(t *testing.T) {
	store := &SQLSessionStore{DB: closedTestDB(t)}
	ctx := context.Background()
	if err := store.CreateSession(ctx, sampleSession("hash", time.Unix(1_700_000_000, 0))); err == nil || !strings.Contains(err.Error(), "create session") {
		t.Fatalf("CreateSession = %v, want the create-session error", err)
	}
	if n, err := store.DeleteSessionsForUser(ctx, "alice"); err == nil || n != 0 {
		t.Fatalf("DeleteSessionsForUser = %d, %v; want 0 and an error", n, err)
	}
	if n, err := store.DeleteExpiredSessions(ctx, time.Now()); err == nil || n != 0 {
		t.Fatalf("DeleteExpiredSessions = %d, %v; want 0 and an error", n, err)
	}
}

// TestSQLUserStoreExecErrors covers session.go:244-245.
func TestSQLUserStoreExecErrors(t *testing.T) {
	store := &SQLUserStore{DB: closedTestDB(t)}
	err := store.UpsertUser(context.Background(), LocalUser{Username: "alice"})
	if err == nil || !strings.Contains(err.Error(), "save local user") {
		t.Fatalf("UpsertUser = %v, want the save-local-user error", err)
	}
}

// TestGetSessionScanError covers session.go:213-214: a NULL timestamp in a
// NOT NULL column fails the scan with a non-ErrNoRows error.
func TestGetSessionScanError(t *testing.T) {
	store := &SQLSessionStore{DB: nullSessionViewDB(t)}
	_, ok, err := store.GetSession(context.Background(), HashToken("view-token"))
	if ok || err == nil || !strings.Contains(err.Error(), "read session") {
		t.Fatalf("GetSession = ok=%v, err=%v; want a read-session error", ok, err)
	}
}

// TestListUsersQueryError covers session.go:258-259 with a dropped table.
func TestListUsersQueryError(t *testing.T) {
	db := testSQLDB(t)
	if _, err := db.Exec(`DROP TABLE auth_local_users`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := (&SQLUserStore{DB: db}).ListUsers(context.Background()); err == nil {
		t.Fatal("ListUsers succeeded without its table")
	}
}

// TestListUsersScanError covers session.go:265-266.
func TestListUsersScanError(t *testing.T) {
	_, err := (&SQLUserStore{DB: nullUserViewDB(t)}).ListUsers(context.Background())
	if err == nil || !strings.Contains(err.Error(), "read local user") {
		t.Fatalf("ListUsers = %v, want the read-local-user error", err)
	}
}

// TestGetUserScanError covers session.go:292-293 on the single-user query.
func TestGetUserScanError(t *testing.T) {
	_, ok, err := (&SQLUserStore{DB: nullUserViewDB(t)}).GetUser(context.Background(), "alice")
	if ok || err == nil || !strings.Contains(err.Error(), "read local user") {
		t.Fatalf("GetUser = ok=%v, err=%v; want a read-local-user error", ok, err)
	}
}
