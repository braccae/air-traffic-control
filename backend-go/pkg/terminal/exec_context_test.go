package terminal_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/terminal"
)

// contextRecordingRunner blocks until the request context is done and records
// what the handler passed down, proving cancellation and deadlines propagate.
type contextRecordingRunner struct {
	err error
}

func (r *contextRecordingRunner) RunNodeCommand(ctx context.Context, node *nodeapi.Object, command string, timeout time.Duration) (string, error) {
	<-ctx.Done()
	r.err = ctx.Err()
	return "", ctx.Err()
}

func TestTerminalExec_ContextOutcomeReachesRunner(t *testing.T) {
	cases := []struct {
		name    string
		context func() (context.Context, context.CancelFunc)
		want    error
	}{
		{
			name: "canceled",
			context: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			want: context.Canceled,
		},
		{
			name: "deadline exceeded",
			context: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 5*time.Millisecond)
			},
			want: context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &contextRecordingRunner{}
			api := terminal.NewAPI(nil, runner, &mockStore{})
			mux := http.NewServeMux()
			api.Register(mux)

			ctx, cancel := tc.context()
			defer cancel()

			body := bytes.NewBufferString(`{"command": "uptime", "host": "localhost"}`)
			req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body).WithContext(ctx)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if runner.err != tc.want {
				t.Fatalf("runner saw context error %v, want %v", runner.err, tc.want)
			}

			// With no command output the handler falls back to the diagnostic
			// parser, which knows uptime.
			res := decodeExec(t, rec)
			if !res.Success || res.ExitCode != 0 || res.Output == "" {
				t.Fatalf("expected uptime fallback output, got %+v", res)
			}
		})
	}
}
