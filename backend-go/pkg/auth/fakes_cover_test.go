package auth

import (
	"context"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// failingStore delegates to a MemoryStore but can fail a chosen method on
// demand, so every store-error return in the handlers is reachable offline.
// It implements both UserStore and SessionStore.
type failingStore struct {
	*MemoryStore
	getErr, upsertErr, deleteErr, listErr, deleteForUserErr error
}

func (f *failingStore) GetUser(ctx context.Context, username string) (LocalUser, bool, error) {
	if f.getErr != nil {
		return LocalUser{}, false, f.getErr
	}
	return f.MemoryStore.GetUser(ctx, username)
}

func (f *failingStore) UpsertUser(ctx context.Context, u LocalUser) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	return f.MemoryStore.UpsertUser(ctx, u)
}

func (f *failingStore) DeleteUser(ctx context.Context, username string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.MemoryStore.DeleteUser(ctx, username)
}

func (f *failingStore) ListUsers(ctx context.Context) ([]LocalUser, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.MemoryStore.ListUsers(ctx)
}

func (f *failingStore) DeleteSessionsForUser(ctx context.Context, username string) (int64, error) {
	if f.deleteForUserErr != nil {
		return 0, f.deleteForUserErr
	}
	return f.MemoryStore.DeleteSessionsForUser(ctx, username)
}

// coverEnv is an API with a failure-injectable store over a memory store, so a
// handler write is visible to the next read.
type coverEnv struct {
	api   *API
	mem   *MemoryStore
	store *failingStore
}

func newCoverEnv(t *testing.T, tune ...func(*Options)) *coverEnv {
	t.Helper()
	mem := NewMemoryStore()
	store := &failingStore{MemoryStore: mem}
	opts := Options{
		Settings:      settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()),
		Now:           func() time.Time { return time.Unix(1_800_000_000, 0) },
		Sessions:      store,
		Users:         store,
		HashPassword:  func(pw string) (string, error) { return "hash:" + pw, nil },
		CheckPassword: func(hash, pw string) bool { return hash == "hash:"+pw },
	}
	for _, fn := range tune {
		fn(&opts)
	}
	api, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &coverEnv{api: api, mem: mem, store: store}
}
