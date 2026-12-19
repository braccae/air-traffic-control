package ansqueue

import "testing"

// TestTaskMarshalJSONReportsStepError: a step parameter that cannot be encoded
// must fail the task marshal with the encoder error.
func TestTaskMarshalJSONReportsStepError(t *testing.T) {
	task := Task{
		Title: "unencodable",
		Steps: []Step{{
			Name:       "bad",
			Module:     "ansible.builtin.ping",
			Parameters: map[string]any{"ch": make(chan int)},
		}},
	}
	if _, err := task.MarshalJSON(); err == nil {
		t.Fatal("MarshalJSON must report an unencodable parameter")
	}
}
