package auth

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func testSQLDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return db
}

func TestHashToken(t *testing.T) {
	a := HashToken("token-a")
	if a == "token-a" {
		t.Fatal("hash must not equal the raw token")
	}
	if a != HashToken("token-a") {
		t.Fatal("hash must be deterministic")
	}
	if a == HashToken("token-b") {
		t.Fatal("different tokens must hash differently")
	}
	if len(a) != 64 {
		t.Fatalf("hash length = %d, want 64 hex chars", len(a))
	}
}

func sampleSession(hash string, now time.Time) Session {
	return Session{
		TokenHash: hash,
		Principal: Principal{
			Username:    "alice",
			DisplayName: "Alice",
			Email:       "alice@example.com",
			Role:        RoleOperator,
			Method:      MethodLocal,
			Subject:     "local:alice",
		},
		CreatedAt:  now,
		ExpiresAt:  now.Add(time.Hour),
		LastSeenAt: now,
	}
}

func exerciseSessionStore(t *testing.T, store SessionStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	sess := sampleSession(HashToken("tok"), now)

	if err := store.CreateSession(ctx, sess); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, ok, err := store.GetSession(ctx, sess.TokenHash)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.Principal.Username != "alice" || got.Principal.Role != RoleOperator || got.Principal.Method != MethodLocal {
		t.Fatalf("round-trip mismatch: %+v", got.Principal)
	}
	if !got.ExpiresAt.Equal(sess.ExpiresAt.Truncate(time.Second)) && !got.ExpiresAt.Equal(sess.ExpiresAt) {
		t.Fatalf("expiry mismatch: %v vs %v", got.ExpiresAt, sess.ExpiresAt)
	}

	if _, ok, _ := store.GetSession(ctx, HashToken("missing")); ok {
		t.Fatal("missing session must not resolve")
	}

	if err := store.TouchSession(ctx, sess.TokenHash, now.Add(time.Minute)); err != nil {
		t.Fatalf("touch: %v", err)
	}
	got, _, _ = store.GetSession(ctx, sess.TokenHash)
	if got.LastSeenAt.Before(now.Add(time.Minute).Add(-time.Second)) {
		t.Fatalf("last seen not updated: %v", got.LastSeenAt)
	}

	// Expired cleanup removes only the expired row.
	expired := sampleSession(HashToken("old"), now.Add(-2*time.Hour))
	expired.ExpiresAt = now.Add(-time.Hour)
	if err := store.CreateSession(ctx, expired); err != nil {
		t.Fatalf("create expired: %v", err)
	}
	n, err := store.DeleteExpiredSessions(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("cleanup = %d, %v; want 1, nil", n, err)
	}
	if _, ok, _ := store.GetSession(ctx, expired.TokenHash); ok {
		t.Fatal("expired session survived cleanup")
	}

	// Per-user revocation.
	if _, err := store.DeleteSessionsForUser(ctx, "alice"); err != nil {
		t.Fatalf("delete for user: %v", err)
	}
	if _, ok, _ := store.GetSession(ctx, sess.TokenHash); ok {
		t.Fatal("session survived user revocation")
	}

	if err := store.DeleteSession(ctx, sess.TokenHash); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestMemorySessionStore(t *testing.T) { exerciseSessionStore(t, NewMemoryStore()) }

func TestSQLSessionStore(t *testing.T) {
	db := testSQLDB(t)
	exerciseSessionStore(t, &SQLSessionStore{DB: db})
}

func exerciseUserStore(t *testing.T, store UserStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)

	if n, _ := store.CountUsers(ctx); n != 0 {
		t.Fatalf("initial count = %d", n)
	}
	if _, ok, _ := store.GetUser(ctx, "nobody"); ok {
		t.Fatal("unknown user resolved")
	}

	u := LocalUser{Username: "Admin", PasswordHash: "hash-1", Role: RoleAdmin, DisplayName: "Admin", CreatedAt: now, UpdatedAt: now}
	if err := store.UpsertUser(ctx, u); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, ok, err := store.GetUser(ctx, "admin")
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.Username != "admin" || got.Role != RoleAdmin {
		t.Fatalf("round trip: %+v", got)
	}

	u.PasswordHash = "hash-2"
	u.Role = RoleViewer
	if err := store.UpsertUser(ctx, u); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _, _ = store.GetUser(ctx, "admin")
	if got.PasswordHash != "hash-2" || got.Role != RoleViewer {
		t.Fatalf("update not persisted: %+v", got)
	}

	list, err := store.ListUsers(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if err := store.DeleteUser(ctx, "admin"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n, _ := store.CountUsers(ctx); n != 0 {
		t.Fatalf("count after delete = %d", n)
	}
}

func TestMemoryUserStore(t *testing.T) { exerciseUserStore(t, NewMemoryStore()) }

func TestSQLUserStore(t *testing.T) {
	db := testSQLDB(t)
	exerciseUserStore(t, &SQLUserStore{DB: db})
}

func TestEnsureSchemaIdempotent(t *testing.T) {
	db := testSQLDB(t)
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	if err := EnsureSchema(nil); err == nil {
		t.Fatal("nil db must fail loudly")
	}
}
