package playbooklib

import (
	"context"
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"

	"air-traffic-control/backend/pkg/ansqueue"
)

const stagerCategory = "playbook-library"

var (
	errStagerUnavailable    = errors.New("playbook library stager unavailable")
	errStageContextRequired = errors.New("playbook stage context is required")
	errInvalidStageRequest  = errors.New("invalid playbook stage request")
	errInvalidRenderedYAML  = errors.New("rendered playbook YAML is invalid")
)

// ansqueueStager is the concrete staging-only QueueStager. It only enqueues a
// staged ansqueue.Task; it never calls the runner or any execution path.
type ansqueueStager struct{ store *ansqueue.Store }

// NewAnsQueueStager returns a QueueStager that stages rendered playbook-library
// jobs into the shared Ansible mutation queue as StatusStaged tasks.
func NewAnsQueueStager(store *ansqueue.Store) QueueStager {
	return &ansqueueStager{store: store}
}

// StageTask converts a rendered playbook-library job into a staged queue task
// and persists it through ansqueue.Store.Enqueue. Errors never include the
// submitted parameters, YAML, or target host.
func (s *ansqueueStager) StageTask(ctx context.Context, req StageRequest) (StageReceipt, error) {
	if s == nil || s.store == nil {
		return StageReceipt{}, errStagerUnavailable
	}
	if ctx == nil {
		return StageReceipt{}, errStageContextRequired
	}
	if err := ctx.Err(); err != nil {
		return StageReceipt{}, err
	}
	job, ok := GetJob(req.JobID)
	if !ok {
		return StageReceipt{}, errInvalidStageRequest
	}
	target, err := ValidateHostname(req.TargetHost)
	if err != nil {
		return StageReceipt{}, errInvalidStageRequest
	}
	if req.YAML == "" {
		return StageReceipt{}, errInvalidRenderedYAML
	}
	steps, err := stepsFromRenderedYAML(req.YAML)
	if err != nil {
		return StageReceipt{}, err
	}
	// The request's check mode is authoritative for every staged step.
	for i := range steps {
		if req.CheckMode {
			steps[i].CheckMode = ansqueue.BoolPtr(true)
		} else {
			steps[i].CheckMode = nil
		}
	}
	title := fmt.Sprintf("%s on %s", job.Name, target)
	if req.JobName != "" {
		title = fmt.Sprintf("%s on %s", req.JobName, target)
	}
	stored, err := s.store.Enqueue(ansqueue.Task{
		Title:           title,
		TargetNodeID:    target,
		TargetNodeName:  target,
		TargetHostRoute: target,
		Category:        stagerCategory,
		PrimaryModule:   steps[0].Module,
		Steps:           steps,
		Become:          ansqueue.BoolPtr(true),
		Status:          ansqueue.StatusStaged,
	})
	if err != nil {
		return StageReceipt{}, fmt.Errorf("stage playbook task: %w", err)
	}
	return StageReceipt{
		Staged: true, TaskID: stored.ID, JobID: req.JobID,
		TargetHost: target, CheckMode: req.CheckMode,
	}, nil
}

func stepsFromRenderedYAML(document string) ([]ansqueue.Step, error) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(document), &root); err != nil {
		return nil, errInvalidRenderedYAML
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return nil, errInvalidRenderedYAML
	}
	plays := root.Content[0]
	if plays.Kind != yaml.SequenceNode || len(plays.Content) == 0 {
		return nil, errInvalidRenderedYAML
	}
	var steps []ansqueue.Step
	for _, play := range plays.Content {
		tasks, ok := mappingValue(play, "tasks")
		if !ok || tasks.Kind != yaml.SequenceNode || len(tasks.Content) == 0 {
			return nil, errInvalidRenderedYAML
		}
		for _, task := range tasks.Content {
			step, err := stepFromNode(task)
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
		}
	}
	if len(steps) == 0 {
		return nil, errInvalidRenderedYAML
	}
	return steps, nil
}

func mappingValue(node *yaml.Node, key string) (*yaml.Node, bool) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1], true
		}
	}
	return nil, false
}

func stepFromNode(node *yaml.Node) (ansqueue.Step, error) {
	if node == nil || node.Kind != yaml.MappingNode {
		return ansqueue.Step{}, errInvalidRenderedYAML
	}
	var step ansqueue.Step
	hasModule := false
	decode := func(n *yaml.Node, dst any) error {
		if err := n.Decode(dst); err != nil {
			return errInvalidRenderedYAML
		}
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		var err error
		switch key {
		case "name":
			err = decode(value, &step.Name)
		case "check_mode":
			var checkMode bool
			if err = decode(value, &checkMode); err == nil {
				step.CheckMode = ansqueue.BoolPtr(checkMode)
			}
		case "changed_when":
			err = decode(value, &step.ChangedWhen)
		case "failed_when":
			err = decode(value, &step.FailedWhen)
		default:
			if hasModule || key == "" || (value.Kind != yaml.MappingNode && value.Tag != "!!null") {
				return ansqueue.Step{}, errInvalidRenderedYAML
			}
			params := map[string]any{}
			if value.Tag != "!!null" {
				err = decode(value, &params)
			}
			step.Module, step.Parameters, hasModule = key, params, true
		}
		if err != nil {
			return ansqueue.Step{}, err
		}
	}
	if !hasModule || step.Module == "" {
		return ansqueue.Step{}, errInvalidRenderedYAML
	}
	return step, nil
}
