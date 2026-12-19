package hostcache

import (
	"encoding/json"
	"testing"
)

// TestCronScheduleOptionalFieldsRoundTrip stores a schedule with every
// optional column populated and reads it back through both list paths. The
// NULL branches are already covered elsewhere; this covers the non-NULL
// pointer assignments for next/last run and the last-run outcome fields.
func TestCronScheduleOptionalFieldsRoundTrip(t *testing.T) {
	store := openInvalidationStore(t)
	nextRun, lastRun := int64(2000), int64(1000)
	status, taskID, lastErr := "FAILED", "task-1", "boom"
	requireNoError(t, store.UpsertCronSchedule(CronSchedule{
		ID: "c1", Name: "nightly", CronExpression: "0 3 * * *", Enabled: true,
		ScopeKind: "host", ScopeTarget: "n1", TaskKind: "backup",
		PayloadJSON: json.RawMessage(`{"a":1}`), CreatedAt: 1, UpdatedAt: 1,
		NextRunAt: &nextRun, LastRunAt: &lastRun,
		LastRunStatus: &status, LastRunTaskID: &taskID, LastRunError: &lastErr,
	}), "UpsertCronSchedule")

	requireFields := func(t *testing.T, cs CronSchedule, from string) {
		t.Helper()
		if cs.NextRunAt == nil || *cs.NextRunAt != nextRun ||
			cs.LastRunAt == nil || *cs.LastRunAt != lastRun ||
			cs.LastRunStatus == nil || *cs.LastRunStatus != status ||
			cs.LastRunTaskID == nil || *cs.LastRunTaskID != taskID ||
			cs.LastRunError == nil || *cs.LastRunError != lastErr {
			t.Fatalf("%s = %+v, optional fields not round-tripped", from, cs)
		}
	}

	all, err := store.GetAllCronSchedules()
	requireNoError(t, err, "GetAllCronSchedules")
	if len(all) != 1 {
		t.Fatalf("GetAllCronSchedules = %+v, want one row", all)
	}
	requireFields(t, all[0], "GetAllCronSchedules")

	due, err := store.ListDueCronSchedules(nextRun + 1)
	requireNoError(t, err, "ListDueCronSchedules")
	if len(due) != 1 {
		t.Fatalf("ListDueCronSchedules = %+v, want one due row", due)
	}
	requireFields(t, due[0], "ListDueCronSchedules")
}
