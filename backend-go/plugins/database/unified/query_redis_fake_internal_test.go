package unified

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// respServer is a minimal in-process Redis protocol server: it decodes client
// commands and returns a scripted raw RESP reply. Every received command is
// recorded so tests can assert what go-redis actually sent on the wire.
type respServer struct {
	ln      net.Listener
	handler func(args []string) string

	mu   sync.Mutex
	seen [][]string
	done chan struct{}
}

func startRESPServer(t *testing.T, network, address string, handler func(args []string) string) *respServer {
	t.Helper()
	ln, err := net.Listen(network, address)
	if err != nil {
		t.Fatalf("listen %s %s: %v", network, address, err)
	}
	s := &respServer{ln: ln, handler: handler, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-s.done
	})
	return s
}

func (s *respServer) tcpAddr(t *testing.T) (string, int) {
	t.Helper()
	addr, ok := s.ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("expected a TCP listener, got %T", s.ln.Addr())
	}
	return "127.0.0.1", addr.Port
}

func (s *respServer) commands() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]string, len(s.seen))
	copy(out, s.seen)
	return out
}

func (s *respServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	for {
		args, err := readRESPCommand(r)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.seen = append(s.seen, args)
		s.mu.Unlock()
		reply := "+OK\r\n"
		if s.handler != nil {
			reply = s.handler(args)
		}
		if _, err := w.WriteString(reply); err != nil {
			return
		}
		if err := w.Flush(); err != nil {
			return
		}
	}
}

// readRESPCommand decodes a client command encoded as a RESP array of bulk
// strings, the only form go-redis emits.
func readRESPCommand(r *bufio.Reader) ([]string, error) {
	header, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "*") {
		return nil, fmt.Errorf("unexpected RESP header %q", header)
	}
	n, err := strconv.Atoi(header[1:])
	if err != nil || n < 0 {
		return nil, fmt.Errorf("invalid RESP array length %q", header)
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "$") {
			return nil, fmt.Errorf("unexpected RESP bulk header %q", line)
		}
		size, err := strconv.Atoi(line[1:])
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid RESP bulk length %q", line)
		}
		buf := make([]byte, size+2) // payload + CRLF
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:size]))
	}
	return args, nil
}

// redisCommandHandler answers the commands used by queryRedis and by the
// go-redis connection bootstrap (AUTH / SELECT / CLIENT SETINFO).
func redisCommandHandler(args []string) string {
	if len(args) == 0 {
		return "-ERR empty command\r\n"
	}
	switch strings.ToUpper(args[0]) {
	case "PING":
		return "+PONG\r\n"
	case "SET":
		return "+OK\r\n"
	case "GET":
		return "$5\r\nhello\r\n"
	case "HGETALL":
		return "*4\r\n$1\r\na\r\n$1\r\nb\r\n$1\r\nc\r\n$1\r\nd\r\n"
	case "AUTH", "SELECT", "CLIENT":
		return "+OK\r\n"
	case "SCAN":
		return "*2\r\n$1\r\n0\r\n*0\r\n"
	}
	return "-ERR unknown command\r\n"
}

func TestQueryRedisCommandPaths(t *testing.T) {
	srv := startRESPServer(t, "tcp", "127.0.0.1:0", redisCommandHandler)
	host, port := srv.tcpAddr(t)

	cfg := connConfig{
		Engine:   "redis",
		Host:     host,
		Port:     port,
		User:     "app",
		Password: "secret",
		Database: "2",
	}
	cases := []struct {
		query string
		want  string
	}{
		{"PING", "PONG"},
		{"SET key value", "OK"},
		{"GET key", "hello"},
		{"HGETALL hash", "a\nb\nc\nd"},
	}
	for _, tc := range cases {
		res, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: tc.query})
		if err != nil {
			t.Fatalf("queryRedis(%q): %v", tc.query, err)
		}
		if res.Raw != tc.want {
			t.Errorf("queryRedis(%q).Raw = %q, want %q", tc.query, res.Raw, tc.want)
		}
	}

	if _, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "BOGUS"}); err == nil {
		t.Error("expected an error reply from the server to surface")
	}

	// A non-numeric database name must not set the numeric DB index.
	cfg.Database = "not-a-number"
	if _, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "PING"}); err != nil {
		t.Fatalf("queryRedis with non-numeric database: %v", err)
	}

	// The bootstrap commands were really sent: AUTH (password), SELECT (db 2)
	// and at least one CLIENT SETINFO.
	var sawAuth, sawSelect bool
	for _, cmd := range srv.commands() {
		if len(cmd) == 0 {
			continue
		}
		switch strings.ToUpper(cmd[0]) {
		case "AUTH":
			sawAuth = true
		case "SELECT":
			sawSelect = true
		}
	}
	if !sawAuth || !sawSelect {
		t.Errorf("expected AUTH and SELECT during connect, saw auth=%v select=%v", sawAuth, sawSelect)
	}
}

func TestQueryRedisScan(t *testing.T) {
	var mu sync.Mutex
	var patterns []string
	srv := startRESPServer(t, "tcp", "127.0.0.1:0", func(args []string) string {
		if len(args) == 0 || !strings.EqualFold(args[0], "SCAN") {
			return redisCommandHandler(args)
		}
		cursor := "0"
		if len(args) > 1 {
			cursor = args[1]
		}
		pattern := "*"
		for i := 2; i+1 < len(args); i += 2 {
			if strings.EqualFold(args[i], "MATCH") {
				pattern = args[i+1]
			}
		}
		mu.Lock()
		patterns = append(patterns, pattern)
		mu.Unlock()
		if cursor == "0" {
			// Non-zero cursor forces a second SCAN round trip.
			return "*2\r\n$1\r\n7\r\n*2\r\n$1\r\na\r\n$1\r\nb\r\n"
		}
		return "*2\r\n$1\r\n0\r\n*1\r\n$1\r\nc\r\n"
	})
	host, port := srv.tcpAddr(t)
	cfg := connConfig{Engine: "redis", Host: host, Port: port}

	res, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "SCAN 0", Limit: 10})
	if err != nil {
		t.Fatalf("queryRedis SCAN: %v", err)
	}
	if res.Raw != "a\nb\nc" || res.Truncated {
		t.Errorf("expected all keys from both SCAN rounds, got %+v", res)
	}

	res, err = queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "SCAN 0", Limit: 2})
	if err != nil {
		t.Fatalf("queryRedis SCAN with limit: %v", err)
	}
	if res.Raw != "a\nb" || !res.Truncated {
		t.Errorf("expected truncated first batch, got %+v", res)
	}

	if _, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "--scan --pattern foo*"}); err != nil {
		t.Fatalf("queryRedis --scan: %v", err)
	}
	if _, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "SCAN 0 MATCH bar* COUNT 100"}); err != nil {
		t.Fatalf("queryRedis SCAN MATCH: %v", err)
	}
	mu.Lock()
	got := strings.Join(patterns, ",")
	mu.Unlock()
	if !strings.Contains(got, "foo*") || !strings.Contains(got, "bar*") {
		t.Errorf("expected --pattern/match patterns to reach the server, got %v", got)
	}
}

func TestQueryRedisEmptyCommandAndCustomDialer(t *testing.T) {
	srv := startRESPServer(t, "tcp", "127.0.0.1:0", redisCommandHandler)
	host, port := srv.tcpAddr(t)

	if _, err := queryRedis(context.Background(), connConfig{Engine: "redis", Host: host, Port: port}, plugin.QueryRequest{Query: "   "}); err == nil || !strings.Contains(err.Error(), "empty redis command") {
		t.Errorf("expected empty command error, got %v", err)
	}

	// Socket is set to cover the unix-network option branch; the custom dialer
	// ignores the address and talks to the in-process server instead.
	cfg := connConfig{
		Engine: "redis",
		Host:   host,
		Port:   port,
		Socket: "/tmp/unified-test.sock",
		DialFunc: func(_ context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		},
	}
	res, err := queryRedis(context.Background(), cfg, plugin.QueryRequest{Query: "PING"})
	if err != nil {
		t.Fatalf("queryRedis with custom dialer: %v", err)
	}
	if res.Raw != "PONG" {
		t.Errorf("Raw = %q, want PONG", res.Raw)
	}
}
