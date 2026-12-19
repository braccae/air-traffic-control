package unified

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

// TestOpenSQLPostgresParseConfigError covers the pgx.ParseConfig failure path:
// a negative port produces a DSN the driver cannot parse, so openSQL must
// return the parse error instead of panicking or dialing.
func TestOpenSQLPostgresParseConfigError(t *testing.T) {
	_, err := openSQL(context.Background(), connConfig{
		Engine: "postgres",
		Host:   "127.0.0.1",
		Port:   -1,
		DialFunc: func(context.Context, string, string) (net.Conn, error) {
			t.Error("must not dial when the DSN cannot be parsed")
			return nil, errors.New("unexpected dial")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid port") {
		t.Fatalf("expected an invalid port parse error, got %v", err)
	}
}

// TestOpenSQLMySQLCustomDialer covers the dialer adapter installed on the
// go-sql-driver connector: the ping must route through connConfig.DialFunc.
func TestOpenSQLMySQLCustomDialer(t *testing.T) {
	sentinel := errors.New("dial refused")
	dialed := false
	_, err := openSQL(context.Background(), connConfig{
		Engine: "mariadb",
		Host:   "127.0.0.1",
		Port:   3306,
		DialFunc: func(_ context.Context, network, addr string) (net.Conn, error) {
			dialed = true
			if network != "tcp" {
				t.Errorf("network = %q, want tcp", network)
			}
			if addr != "127.0.0.1:3306" {
				t.Errorf("addr = %q, want 127.0.0.1:3306", addr)
			}
			return nil, sentinel
		},
	})
	if !dialed {
		t.Fatal("expected the custom dialer to be used during ping")
	}
	if err == nil || !strings.Contains(err.Error(), "connect to mariadb at") {
		t.Fatalf("expected a wrapped connect error, got %v", err)
	}
}
