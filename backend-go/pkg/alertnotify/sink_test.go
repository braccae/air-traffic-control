package alertnotify

import (
	"bytes"
	"context"
	"log"
	"testing"

	"air-traffic-control/backend/pkg/alertsapi"
)

func TestOnPayloadHook(t *testing.T) {
	hook := newWebhook(t)
	src := &fakeSource{result: resultOf(alert("h1", "host1", alertsapi.SeverityCritical, "disk_usage", "/", "full"))}
	var logs bytes.Buffer
	n := newNotifier(src, hook.url(), &logs)
	var got []Payload
	n.OnPayload = func(p Payload) { got = append(got, p) }

	if out := n.RunOnce(context.Background()); out.Err != nil {
		t.Fatalf("RunOnce: %v", out.Err)
	}
	if len(got) != 1 || len(got[0].Active) != 1 || len(got[0].Resolved) != 0 {
		t.Fatalf("hook payloads = %+v", got)
	}

	// An unchanged snapshot produces no transitions and must not call the hook.
	got = nil
	_ = n.RunOnce(context.Background())
	if len(got) != 0 {
		t.Fatalf("hook called without transitions: %+v", got)
	}

	// A disappeared alert produces a resolved payload.
	src.set(resultOf(), nil)
	_ = n.RunOnce(context.Background())
	if len(got) != 1 || len(got[0].Resolved) != 1 || len(got[0].Active) != 0 {
		t.Fatalf("resolved hook payloads = %+v", got)
	}
}

func TestOnPayloadHookFiresWhenDeliveryFails(t *testing.T) {
	hook := newWebhook(t)
	hook.setStatus(500)
	src := &fakeSource{result: resultOf(alert("h1", "host1", alertsapi.SeverityWarning, "cpu_temperature", "cpu", "hot"))}
	n := newNotifier(src, hook.url(), &bytes.Buffer{})
	called := 0
	n.OnPayload = func(Payload) { called++ }
	if out := n.RunOnce(context.Background()); out.Err == nil {
		t.Fatal("expected a delivery error")
	}
	if called != 1 {
		t.Fatalf("hook called %d times, want 1", called)
	}
}

func TestOnPayloadHookHistoryOnly(t *testing.T) {
	src := &fakeSource{result: resultOf(alert("h1", "host1", alertsapi.SeverityWarning, "memory_usage", "mem", "high"))}
	n := &Notifier{Source: src, History: &fakeRecorder{}, Logger: log.New(&bytes.Buffer{}, "", 0)}
	var got []Payload
	n.OnPayload = func(p Payload) { got = append(got, p) }
	if out := n.RunOnce(context.Background()); out.Err != nil {
		t.Fatalf("RunOnce: %v", out.Err)
	}
	if len(got) != 1 || len(got[0].Active) != 1 {
		t.Fatalf("hook payloads = %+v", got)
	}
}
