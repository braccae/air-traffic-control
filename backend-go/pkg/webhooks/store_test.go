package webhooks

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// testSQLStore opens an in-memory SQLite database with the webhooks schema.
func testSQLStore(t *testing.T) *SQLStore {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	store := &SQLStore{DB: db}
	if err := store.EnsureSchema(); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return store
}

func testSubscription() Subscription {
	return Subscription{
		ID: "0123456789abcdef0123456789abcdef", Name: "ops", URL: "https://example.com/hook",
		Events: []string{EventAlertFired, EventAlertResolved}, Enabled: true,
		Secret: "whsec_test", CreatedAt: time.Unix(1700000000, 0),
	}
}

func TestSQLStoreRoundTrip(t *testing.T) {
	store := testSQLStore(t)
	ctx := context.Background()
	want := testSubscription()
	if err := store.Create(ctx, want); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, ok, err := store.Get(ctx, want.ID)
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	if got.Name != want.Name || got.URL != want.URL || got.Secret != want.Secret || !got.Enabled {
		t.Fatalf("Get = %+v, want %+v", got, want)
	}
	if len(got.Events) != 2 || got.Events[0] != EventAlertFired || got.Events[1] != EventAlertResolved {
		t.Fatalf("Events = %v", got.Events)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, want.CreatedAt)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 1 || list[0].ID != want.ID {
		t.Fatalf("List = %+v, %v", list, err)
	}
	deleted, err := store.Delete(ctx, want.ID)
	if err != nil || !deleted {
		t.Fatalf("Delete = %v, %v", deleted, err)
	}
	if _, ok, _ := store.Get(ctx, want.ID); ok {
		t.Fatal("subscription still present after Delete")
	}
	if deleted, err := store.Delete(ctx, want.ID); err != nil || deleted {
		t.Fatalf("second Delete = %v, %v", deleted, err)
	}
}

func TestSQLStoreDuplicateAndEmptyEvents(t *testing.T) {
	store := testSQLStore(t)
	ctx := context.Background()
	sub := testSubscription()
	sub.Events = nil
	sub.Enabled = false
	if err := store.Create(ctx, sub); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Create(ctx, sub); err == nil || !strings.Contains(err.Error(), "create subscription") {
		t.Fatalf("duplicate Create error = %v", err)
	}
	got, ok, err := store.Get(ctx, sub.ID)
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	if got.Events != nil {
		t.Fatalf("Events = %v, want nil", got.Events)
	}
	if got.Enabled {
		t.Fatal("Enabled = true, want false")
	}
}

func TestSQLStoreEnsureSchemaIdempotentAndNilDB(t *testing.T) {
	store := testSQLStore(t)
	if err := store.EnsureSchema(); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	if err := (&SQLStore{}).EnsureSchema(); err == nil {
		t.Fatal("EnsureSchema with nil DB must fail")
	}
}

func TestSQLStoreClosedDB(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	store := &SQLStore{DB: db}
	_ = db.Close()
	ctx := context.Background()
	if err := store.EnsureSchema(); err == nil {
		t.Fatal("EnsureSchema on a closed DB must fail")
	}
	if err := store.Create(ctx, testSubscription()); err == nil {
		t.Fatal("Create on a closed DB must fail")
	}
	if _, _, err := store.Get(ctx, "x"); err == nil {
		t.Fatal("Get on a closed DB must fail")
	}
	if _, err := store.List(ctx); err == nil {
		t.Fatal("List on a closed DB must fail")
	}
	if _, err := store.Delete(ctx, "x"); err == nil {
		t.Fatal("Delete on a closed DB must fail")
	}
}

func TestSQLStoreMalformedRow(t *testing.T) {
	store := testSQLStore(t)
	if _, err := store.DB.Exec(`INSERT INTO webhook_subscriptions
		(id, name, url, events, enabled, secret, created_at)
		VALUES ('x', 'n', 'u', '', 1, 's', 'not-a-number')`); err != nil {
		t.Fatalf("insert malformed row: %v", err)
	}
	if _, err := store.List(context.Background()); err == nil {
		t.Fatal("List must fail on a malformed row")
	}
}

func TestMemoryStore(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	first := testSubscription()
	second := testSubscription()
	second.ID = "fedcba9876543210fedcba9876543210"
	second.CreatedAt = first.CreatedAt.Add(time.Minute)
	if err := store.Create(ctx, first); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Create(ctx, second); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Create(ctx, first); err == nil {
		t.Fatal("duplicate Create must fail")
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("List = %+v, %v", list, err)
	}
	got, ok, err := store.Get(ctx, second.ID)
	if err != nil || !ok || got.ID != second.ID {
		t.Fatalf("Get = %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := store.Get(ctx, "missing"); ok {
		t.Fatal("Get(missing) must not be found")
	}
	deleted, err := store.Delete(ctx, first.ID)
	if err != nil || !deleted {
		t.Fatalf("Delete = %v, %v", deleted, err)
	}
	if deleted, err := store.Delete(ctx, first.ID); err != nil || deleted {
		t.Fatalf("second Delete = %v, %v", deleted, err)
	}
}

func TestSplitEvents(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{EventAlertFired, []string{EventAlertFired}},
		{" alert.fired , , alert.resolved ", []string{EventAlertFired, EventAlertResolved}},
	}
	for _, tc := range cases {
		got := splitEvents(tc.raw)
		if len(got) != len(tc.want) {
			t.Fatalf("splitEvents(%q) = %v, want %v", tc.raw, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("splitEvents(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		}
	}
}
