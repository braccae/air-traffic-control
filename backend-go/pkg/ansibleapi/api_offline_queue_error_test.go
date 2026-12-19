package ansibleapi

import (
	"net/http"
	"strings"
	"testing"
)

// TestPlaybookQueueExecuteClaimFailure covers the ExecuteNextTask error branch
// of the queue endpoint: the task is staged, but marking it running fails in
// SQLite because a trigger aborts the UPDATE.
func TestPlaybookQueueExecuteClaimFailure(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "blocked.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	if _, err := env.store.SQLDB().Exec(`
		CREATE TRIGGER block_queue_update BEFORE UPDATE ON ansible_queue_tasks
		BEGIN
			SELECT RAISE(ABORT, 'queue update blocked');
		END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	status, res := doJSON(t, env.server, http.MethodPost, "/api/playbooks/blocked.yml/queue", map[string]any{"execute": true})
	if status != http.StatusInternalServerError || res["success"] != false {
		t.Fatalf("execute on a failing queue: %d %v", status, res)
	}
	if msg, _ := res["error"].(string); !strings.Contains(msg, "queue update blocked") {
		t.Errorf("error = %q, want the SQLite failure", msg)
	}
}
