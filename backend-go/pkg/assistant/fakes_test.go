package assistant_test

import (
	"context"
	"fmt"

	"air-traffic-control/backend/pkg/assistant"
)

// fakeDataSource is an offline stand-in for ATC's host cache. It records
// which read methods the tools invoked so tests can prove nothing else ran.
type fakeDataSource struct {
	hosts      []assistant.HostSummary
	host       any
	containers any
	telemetry  any
	sections   map[string]any
	tasks      []assistant.TaskSummary
	pluginData any
	err        error
	calls      []string
}

func (f *fakeDataSource) record(name string) {
	f.calls = append(f.calls, name)
}

func (f *fakeDataSource) ListHosts(context.Context) ([]assistant.HostSummary, error) {
	f.record("ListHosts")
	return f.hosts, f.err
}

func (f *fakeDataSource) GetHost(_ context.Context, query string) (any, error) {
	f.record("GetHost:" + query)
	if f.err != nil {
		return nil, f.err
	}
	return f.host, nil
}

func (f *fakeDataSource) HostContainers(_ context.Context, host string) (any, error) {
	f.record("HostContainers:" + host)
	if f.err != nil {
		return nil, f.err
	}
	return f.containers, nil
}

func (f *fakeDataSource) HostTelemetry(_ context.Context, host string) (any, error) {
	f.record("HostTelemetry:" + host)
	if f.err != nil {
		return nil, f.err
	}
	return f.telemetry, nil
}

func (f *fakeDataSource) HostSection(_ context.Context, host, section string) (any, error) {
	f.record("HostSection:" + host + ":" + section)
	if f.err != nil {
		return nil, f.err
	}
	return f.sections[section], nil
}

func (f *fakeDataSource) ListTasks(_ context.Context, limit int) ([]assistant.TaskSummary, error) {
	f.record(fmt.Sprintf("ListTasks:%d", limit))
	return f.tasks, f.err
}

func (f *fakeDataSource) ReadPlugin(_ context.Context, host, kind, name string) (any, error) {
	f.record("ReadPlugin:" + host + ":" + kind + "/" + name)
	if f.err != nil {
		return nil, f.err
	}
	return f.pluginData, nil
}
