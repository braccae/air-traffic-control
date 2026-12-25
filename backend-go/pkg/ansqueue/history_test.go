package ansqueue

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/auth"
	"air-traffic-control/backend/pkg/hostcache"
)

// seedHistory writes n records through RecordExecution, with increasing
// finished_at values.
func seedHistory(t *testing.T, store *Store, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		rec := ExecutionRecord{
			TaskID: fmt.Sprintf("task-%04d", i), Title: "t", TargetNode: "n",
			TargetHost: "h", Category: "c", StartedAt: int64(i), FinishedAt: int64(i),
		}
		if _, err := store.RecordExecution(rec); err != nil {
			t.Fatalf("RecordExecution %d: %v", i, err)
		}
	}
}

// bulkSeedHistory fills n rows in one statement; read-path tests do not need
// the write path's per-row work.
func bulkSeedHistory(t *testing.T, store *Store, n int) {
	t.Helper()
	if _, err := store.DB().Exec(`
		INSERT INTO ansible_queue_history (task_id, title, target_node, target_host, category, started_at, finished_at)
		WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < ?)
		SELECT 'task-' || n, 't', 'n', 'h', 'c', n, n FROM seq`, n); err != nil {
		t.Fatalf("bulk seed history: %v", err)
	}
}

func TestExecutionHistorySchema(t *testing.T) {
	assertSchema := func(t *testing.T, store *Store) {
		t.Helper()
		var table string
		if err := store.DB().QueryRow(
			`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'ansible_queue_history'`,
		).Scan(&table); err != nil {
			t.Fatalf("history table missing: %v", err)
		}
		var index string
		if err := store.DB().QueryRow(
			`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_ansible_queue_history_finished'`,
		).Scan(&index); err != nil {
			t.Fatalf("history index missing: %v", err)
		}
	}

	// After Open on a fresh database.
	assertSchema(t, newTestStore(t))

	// After New on a database hostcache created first.
	hostStore, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = hostStore.Close() })
	store := New(hostStore.SQLDB())
	if err := store.Err(); err != nil {
		t.Fatalf("New: %v", err)
	}
	assertSchema(t, store)
}

func TestExecutionRecordRoundTrip(t *testing.T) {
	store := newTestStore(t)
	want := ExecutionRecord{
		TaskID: "task-rt", Title: "Restart nginx", TargetNode: "node-a",
		TargetHost: "10.0.0.5", Category: "system", Actor: "alice",
		ActorRole: "operator", Success: true, Changed: true, Failed: false,
		Error: "warn only", DurationMs: 1234, StartedAt: 1000, FinishedAt: 2234,
	}
	stored, err := store.RecordExecution(want)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ID <= 0 {
		t.Fatalf("id = %d, want a positive row id", stored.ID)
	}
	want.ID = stored.ID

	got, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestListExecutionsCorruptRowErrors(t *testing.T) {
	store := newTestStore(t)
	// success = 2 is not a bool: the read must fail loudly, not guess.
	if _, err := store.DB().Exec(`
		INSERT INTO ansible_queue_history (task_id, title, target_node, target_host, category, success, started_at, finished_at)
		VALUES ('bad', 't', 'n', 'h', 'c', 2, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListExecutions(10); err == nil || !strings.Contains(err.Error(), "scan execution history") {
		t.Fatalf("err = %v, want a scan error", err)
	}
}

func TestListExecutionsNewestFirst(t *testing.T) {
	store := newTestStore(t)
	for _, rec := range []ExecutionRecord{
		{TaskID: "old", FinishedAt: 100},
		{TaskID: "newest", FinishedAt: 300},
		{TaskID: "middle", FinishedAt: 200},
		{TaskID: "tie-later-id", FinishedAt: 300},
	} {
		if _, err := store.RecordExecution(rec); err != nil {
			t.Fatal(err)
		}
	}

	got, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, entry := range got {
		ids = append(ids, entry.TaskID)
	}
	if joined := strings.Join(ids, ","); joined != "tie-later-id,newest,middle,old" {
		t.Fatalf("order = %s", joined)
	}
}

func TestListExecutionsLimits(t *testing.T) {
	store := newTestStore(t)
	bulkSeedHistory(t, store, maxExecutionHistoryLimit+5)

	for _, tc := range []struct {
		name  string
		limit int
		want  int
	}{
		{"zero uses default", 0, defaultExecutionHistoryLimit},
		{"negative uses default", -7, defaultExecutionHistoryLimit},
		{"explicit", 12, 12},
		{"max", maxExecutionHistoryLimit, maxExecutionHistoryLimit},
		{"clamped", 9999, maxExecutionHistoryLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.ListExecutions(tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.want {
				t.Fatalf("len = %d, want %d", len(got), tc.want)
			}
		})
	}
}

func TestRecordExecutionPrunes(t *testing.T) {
	store := newTestStore(t)
	seedHistory(t, store, MaxExecutionHistory+5)

	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM ansible_queue_history`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != MaxExecutionHistory {
		t.Fatalf("count = %d, want %d", count, MaxExecutionHistory)
	}

	var oldest string
	if err := store.DB().QueryRow(`SELECT task_id FROM ansible_queue_history ORDER BY id ASC LIMIT 1`).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if oldest != "task-0005" {
		t.Fatalf("oldest = %q, want task-0005 (the first five are pruned)", oldest)
	}

	got, err := store.ListExecutions(1)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("task-%04d", MaxExecutionHistory+4); got[0].TaskID != want {
		t.Fatalf("newest = %q, want %q", got[0].TaskID, want)
	}
}

func TestRecordExecutionPruneErrorReturnsInsertedRow(t *testing.T) {
	store := newTestStore(t)
	bulkSeedHistory(t, store, MaxExecutionHistory)
	if _, err := store.DB().Exec(
		`CREATE TRIGGER block_prune BEFORE DELETE ON ansible_queue_history BEGIN SELECT RAISE(ABORT, 'prune blocked'); END;`,
	); err != nil {
		t.Fatal(err)
	}

	rec, err := store.RecordExecution(ExecutionRecord{TaskID: "over-limit", FinishedAt: 1})
	if err == nil || !strings.Contains(err.Error(), "prune") {
		t.Fatalf("err = %v, want a prune error", err)
	}
	if rec.ID <= 0 || rec.TaskID != "over-limit" {
		t.Fatalf("record = %+v, want the inserted row", rec)
	}
}

func TestExecutionHistoryOnBrokenStore(t *testing.T) {
	store := New(nil)
	if _, err := store.RecordExecution(ExecutionRecord{}); err == nil {
		t.Fatal("RecordExecution on a broken store must return the init error")
	}
	if _, err := store.ListExecutions(10); err == nil {
		t.Fatal("ListExecutions on a broken store must return the init error")
	}
}

func TestExecuteNextTaskRecordsSuccess(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-history-ok"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	outcome, err := store.ExecuteNextTask(context.Background(), Options{
		WorkDir: t.TempDir(), Exec: successExec(), Actor: "alice", ActorRole: "operator",
	})
	if err != nil || outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("outcome = %+v, err = %v", outcome, err)
	}

	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want exactly one row", len(entries))
	}
	entry := entries[0]
	if entry.TaskID != task.ID || !entry.Success || entry.Failed || !entry.Changed {
		t.Fatalf("record = %+v", entry)
	}
	if entry.Actor != "alice" || entry.ActorRole != "operator" {
		t.Fatalf("actor = %q/%q", entry.Actor, entry.ActorRole)
	}
	if entry.Title != "Ping node" || entry.TargetNode != "a" || entry.TargetHost != "10.0.0.5" || entry.Category != "system" {
		t.Fatalf("record = %+v", entry)
	}
	if entry.StartedAt == 0 || entry.FinishedAt < entry.StartedAt || entry.DurationMs < 0 {
		t.Fatalf("timing = %+v", entry)
	}
}

func TestExecuteNextTaskRecordsFailureWithRedactedError(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-history-fail"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	exec := staticExec(ExecResult{Stdout: `{"plays":[{"tasks":[{"hosts":{"a":{"failed":true,"msg":"connect failed: password=\"hunter2\""}}}]}],"stats":{"a":{"failures":1}}}`, ExitCode: 2}, nil)
	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: exec})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Result == nil || outcome.Result.Success || !outcome.Result.Failed {
		t.Fatalf("outcome = %+v", outcome)
	}

	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want exactly one row", len(entries))
	}
	entry := entries[0]
	if entry.Success || !entry.Failed {
		t.Fatalf("record = %+v", entry)
	}
	if !strings.Contains(entry.Error, "connect failed") || strings.Contains(entry.Error, "hunter2") {
		t.Fatalf("error was not redacted: %q", entry.Error)
	}
}

func TestExecuteNextTaskRecordsPanic(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-history-panic"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	outcome, err := store.ExecuteNextTask(context.Background(), Options{
		WorkDir: t.TempDir(),
		Exec: func(context.Context, string, []string, ExecOptions) (ExecResult, error) {
			panic("boom")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Result == nil || !outcome.Result.Failed || !outcome.HaltedOnError {
		t.Fatalf("outcome = %+v", outcome)
	}

	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want exactly one row", len(entries))
	}
	if entries[0].Success || !entries[0].Failed || !strings.Contains(entries[0].Error, "panicked") {
		t.Fatalf("record = %+v", entries[0])
	}
}

func TestExecuteNextTaskEmptyQueueRecordsNothing(t *testing.T) {
	store := newTestStore(t)
	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec()})
	if err != nil || outcome.Result != nil {
		t.Fatalf("outcome = %+v, err = %v", outcome, err)
	}
	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if entries == nil || len(entries) != 0 {
		t.Fatalf("entries = %#v, want a non-nil empty slice", entries)
	}
}

func TestExecuteNextTaskSurvivesHistoryInsertError(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.DB().Exec(
		`CREATE TRIGGER block_history BEFORE INSERT ON ansible_queue_history BEGIN SELECT RAISE(ABORT, 'history blocked'); END;`,
	); err != nil {
		t.Fatal(err)
	}

	task := minimalTask()
	task.ID = "task-history-blocked"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec()})
	if err != nil {
		t.Fatalf("history failure leaked into ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Success || outcome.HaltedOnError {
		t.Fatalf("history failure changed the outcome: %+v", outcome)
	}
	if got := store.Snapshot().Tasks[0]; got.Status != StatusCompleted {
		t.Fatalf("task status = %q, want completed", got.Status)
	}
	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %+v, want none", entries)
	}
}

func TestAPIQueueHistory(t *testing.T) {
	_, store, srv := newTestAPI(t, successExec())

	t.Run("method not allowed", func(t *testing.T) {
		resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/history", "")
		if resp.StatusCode != http.StatusMethodNotAllowed || body["error"] != "Method not allowed" {
			t.Fatalf("status = %d body = %v", resp.StatusCode, body)
		}
	})

	t.Run("invalid limits", func(t *testing.T) {
		for _, query := range []string{"?limit=abc", "?limit=0", "?limit=-2", "?limit=1.5"} {
			resp, body := doRequest(t, srv, http.MethodGet, "/api/queue/history"+query, "")
			if resp.StatusCode != http.StatusBadRequest || body["success"] != false {
				t.Fatalf("%s: status = %d body = %v", query, resp.StatusCode, body)
			}
		}
	})

	t.Run("empty entries is an array", func(t *testing.T) {
		resp, body := doRequest(t, srv, http.MethodGet, "/api/queue/history", "")
		if resp.StatusCode != http.StatusOK || body["success"] != true {
			t.Fatalf("status = %d body = %v", resp.StatusCode, body)
		}
		if entries, ok := body["entries"].([]any); !ok || len(entries) != 0 {
			t.Fatalf("entries = %#v, want []", body["entries"])
		}
	})

	t.Run("records are returned", func(t *testing.T) {
		if _, err := store.RecordExecution(ExecutionRecord{
			TaskID: "task-http", Title: "t", TargetNode: "n", TargetHost: "h", Category: "c", FinishedAt: 10,
		}); err != nil {
			t.Fatal(err)
		}
		resp, body := doRequest(t, srv, http.MethodGet, "/api/queue/history?limit=5", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		entries, ok := body["entries"].([]any)
		if !ok || len(entries) != 1 || entries[0].(map[string]any)["taskId"] != "task-http" {
			t.Fatalf("entries = %v", body["entries"])
		}
	})
}

func TestAPIQueueHistoryClampsLimit(t *testing.T) {
	_, store, srv := newTestAPI(t, successExec())
	bulkSeedHistory(t, store, maxExecutionHistoryLimit+5)

	_, body := doRequest(t, srv, http.MethodGet, "/api/queue/history?limit=9999", "")
	entries, ok := body["entries"].([]any)
	if !ok || len(entries) != maxExecutionHistoryLimit {
		t.Fatalf("entries = %d, want %d", len(entries), maxExecutionHistoryLimit)
	}
}

func TestAPIQueueHistoryStoreError(t *testing.T) {
	_, store, srv := newTestAPI(t, successExec())
	if _, err := store.DB().Exec(`DROP TABLE ansible_queue_history`); err != nil {
		t.Fatal(err)
	}

	resp, body := doRequest(t, srv, http.MethodGet, "/api/queue/history", "")
	if resp.StatusCode != http.StatusInternalServerError || body["success"] != false || body["error"] == nil {
		t.Fatalf("status = %d body = %v", resp.StatusCode, body)
	}
}

// doRawRequest performs a request and returns the raw response body, headers
// and status, without assuming a JSON body.
func doRawRequest(t *testing.T, srv *httptest.Server, method, path string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

const queueHistoryExportHeader = "id,task_id,title,target_node,target_host,category,actor,actor_role,success,changed,failed,error,duration_ms,started_at,finished_at"

var queueHistoryExportFilename = regexp.MustCompile(`^attachment; filename="queue-history-export-\d{8}T\d{6}Z\.csv"$`)

func TestAPIQueueHistoryExport(t *testing.T) {
	t.Run("method not allowed", func(t *testing.T) {
		_, _, srv := newTestAPI(t, successExec())
		resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/history/export", "")
		if resp.StatusCode != http.StatusMethodNotAllowed || body["success"] != false || body["error"] != "Method not allowed" {
			t.Fatalf("status = %d body = %v", resp.StatusCode, body)
		}
	})

	t.Run("invalid limits", func(t *testing.T) {
		_, _, srv := newTestAPI(t, successExec())
		for _, query := range []string{"?limit=abc", "?limit=0", "?limit=-2", "?limit=1.5"} {
			resp, body := doRequest(t, srv, http.MethodGet, "/api/queue/history/export"+query, "")
			if resp.StatusCode != http.StatusBadRequest || body["success"] != false || body["error"] == nil {
				t.Fatalf("%s: status = %d body = %v", query, resp.StatusCode, body)
			}
		}
	})

	t.Run("empty export is header only", func(t *testing.T) {
		_, _, srv := newTestAPI(t, successExec())
		resp, raw := doRawRequest(t, srv, http.MethodGet, "/api/queue/history/export")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); got != "text/csv; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := resp.Header.Get("Content-Disposition"); !queueHistoryExportFilename.MatchString(got) {
			t.Fatalf("Content-Disposition = %q", got)
		}
		if raw != queueHistoryExportHeader+"\n" {
			t.Fatalf("body = %q, want header row only", raw)
		}
	})

	t.Run("rows are newest first with fixed columns", func(t *testing.T) {
		_, store, srv := newTestAPI(t, successExec())
		if _, err := store.RecordExecution(ExecutionRecord{
			TaskID: "task-old", Title: "Restart nginx", TargetNode: "node-a",
			TargetHost: "10.0.0.5", Category: "system", Actor: "alice",
			ActorRole: "operator", Success: true, Changed: true, Failed: false,
			Error: "", DurationMs: 1234, StartedAt: 1000, FinishedAt: 2234,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.RecordExecution(ExecutionRecord{
			TaskID: "task-new", Title: "Stop postgres", TargetNode: "node-b",
			TargetHost: "10.0.0.6", Category: "database", Actor: "bob",
			ActorRole: "admin", Success: false, Changed: false, Failed: true,
			Error: "permission denied", DurationMs: 42, StartedAt: 3000, FinishedAt: 3042,
		}); err != nil {
			t.Fatal(err)
		}
		entries, err := store.ListExecutions(10)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Fatalf("entries = %d, want 2", len(entries))
		}

		resp, raw := doRawRequest(t, srv, http.MethodGet, "/api/queue/history/export")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); got != "text/csv; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := resp.Header.Get("Content-Disposition"); !queueHistoryExportFilename.MatchString(got) {
			t.Fatalf("Content-Disposition = %q", got)
		}

		records, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v", err)
		}
		want := [][]string{
			strings.Split(queueHistoryExportHeader, ","),
			{
				fmt.Sprintf("%d", entries[0].ID), "task-new", "Stop postgres", "node-b",
				"10.0.0.6", "database", "bob", "admin", "false", "false", "true",
				"permission denied", "42", "3000", "3042",
			},
			{
				fmt.Sprintf("%d", entries[1].ID), "task-old", "Restart nginx", "node-a",
				"10.0.0.5", "system", "alice", "operator", "true", "true", "false",
				"", "1234", "1000", "2234",
			},
		}
		if !reflect.DeepEqual(records, want) {
			t.Fatalf("records = %#v, want %#v", records, want)
		}
	})

	t.Run("store error returns 500 JSON", func(t *testing.T) {
		_, store, srv := newTestAPI(t, successExec())
		if _, err := store.DB().Exec(`DROP TABLE ansible_queue_history`); err != nil {
			t.Fatal(err)
		}
		resp, body := doRequest(t, srv, http.MethodGet, "/api/queue/history/export", "")
		if resp.StatusCode != http.StatusInternalServerError || body["success"] != false || body["error"] == nil {
			t.Fatalf("status = %d body = %v", resp.StatusCode, body)
		}
	})
}

func TestAPIQueueHistoryExportNeutralizesFormulaCells(t *testing.T) {
	_, store, srv := newTestAPI(t, successExec())
	records := []ExecutionRecord{
		{
			TaskID: "task-ok", Title: "Restart nginx", TargetNode: "node-a",
			TargetHost: "10.0.0.5", Category: "system", Actor: "alice",
			ActorRole: "operator", Success: true, Changed: false, Failed: false,
			Error: "permission denied", DurationMs: 42, StartedAt: 1000, FinishedAt: 1042,
		},
		{
			TaskID: `=HYPERLINK("http://x")`, Title: "+cmd", TargetNode: "-1+1",
			TargetHost: "@SUM(A1)", Category: "\tcategory", Actor: "=actor",
			ActorRole: "+role", Success: false, Changed: false, Failed: true,
			Error: `=HYPERLINK("http://x")`, DurationMs: 7, StartedAt: 2000, FinishedAt: 2007,
		},
	}
	for _, record := range records {
		if _, err := store.RecordExecution(record); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}

	resp, raw := doRawRequest(t, srv, http.MethodGet, "/api/queue/history/export")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	rows, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("export has %d rows, want header + 2: %v", len(rows), rows)
	}
	wantTrigger := []string{
		fmt.Sprintf("%d", entries[0].ID), `'=HYPERLINK("http://x")`, "'+cmd",
		"'-1+1", "'@SUM(A1)", "'\tcategory", "'=actor", "'+role",
		"false", "false", "true", `'=HYPERLINK("http://x")`, "7", "2000", "2007",
	}
	if !reflect.DeepEqual(rows[1], wantTrigger) {
		t.Fatalf("triggering row = %v, want %v", rows[1], wantTrigger)
	}
	wantNormal := []string{
		fmt.Sprintf("%d", entries[1].ID), "task-ok", "Restart nginx", "node-a",
		"10.0.0.5", "system", "alice", "operator", "true", "false", "false",
		"permission denied", "42", "1000", "1042",
	}
	if !reflect.DeepEqual(rows[2], wantNormal) {
		t.Fatalf("normal row = %v, want %v", rows[2], wantNormal)
	}
}

func TestCsvSafeCell(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"node-a", "node-a"},
		{"10.0.0.1", "10.0.0.1"},
		{"'=already", "'=already"},
		{`=HYPERLINK("http://x")`, `'=HYPERLINK("http://x")`},
		{"+cmd", "'+cmd"},
		{"-1+1", "'-1+1"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\tcmd", "'\tcmd"},
		{"\rcmd", "'\rcmd"},
	}
	for _, tc := range cases {
		if got := csvSafeCell(tc.in); got != tc.want {
			t.Fatalf("csvSafeCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAPIExecuteAttributesActor(t *testing.T) {
	store := newTestStore(t)
	api, err := NewAPI(APIOptions{Store: store, RunOptions: Options{WorkDir: t.TempDir(), Exec: successExec()}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api.Register(mux)

	task := minimalTask()
	task.ID = "task-actor"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/queue/execute", strings.NewReader(`{"taskId":"task-actor"}`))
	req = req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{Username: "alice", Role: auth.RoleOperator}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}

	entries, err := store.ListExecutions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Actor != "alice" || entries[0].ActorRole != "operator" {
		t.Fatalf("entries = %+v", entries)
	}
}
