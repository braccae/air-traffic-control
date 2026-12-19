package unified

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// fakePostgres is a minimal in-process PostgreSQL wire-protocol server: enough
// of the v3 protocol for pgx to connect, ping, prepare, bind, execute and close.
// It lets the SQL query paths run offline against a scripted result set.
type fakePostgres struct {
	columns []string
	// columnOIDs optionally overrides the type OID per column (default: text).
	columnOIDs []uint32
	rows       [][]any
	tag        string
	errText    string
	// errAfterRows makes Execute stream the rows and then fail, exercising the
	// rows.Err branch of the read loop.
	errAfterRows string
}

type fakePostgresServer struct {
	cfg fakePostgres
	ln  net.Listener
	wg  sync.WaitGroup
}

func startFakePostgres(t *testing.T, cfg fakePostgres) *fakePostgresServer {
	t.Helper()
	if cfg.tag == "" {
		cfg.tag = "SELECT 0"
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake postgres: %v", err)
	}
	s := &fakePostgresServer{cfg: cfg, ln: ln}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.handle(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *fakePostgresServer) addr() string { return s.ln.Addr().String() }

func (s *fakePostgresServer) hostPort(t *testing.T) (string, int) {
	t.Helper()
	addr, ok := s.ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("expected a TCP listener, got %T", s.ln.Addr())
	}
	return "127.0.0.1", addr.Port
}

// dialer routes a connection to the fake server regardless of the requested
// address, mirroring what a tsnet/SSH DialFunc does.
func (s *fakePostgresServer) dialer(ctx context.Context, network, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, s.addr())
}

func (s *fakePostgresServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)

	// Startup message: int32 length, int32 protocol version, then key/value
	// pairs. It has no type byte.
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return
	}
	n := int(binary.BigEndian.Uint32(lenBuf[:])) - 4
	if n < 4 || n > 1<<20 {
		return
	}
	if _, err := io.ReadFull(r, make([]byte, n)); err != nil {
		return
	}

	writePGMessage(w, 'R', pgInt32(nil, 0)) // AuthenticationOk
	for _, kv := range [][2]string{
		{"server_version", "16.0"},
		{"server_encoding", "UTF8"},
		{"client_encoding", "UTF8"},
		{"DateStyle", "ISO, MDY"},
		{"TimeZone", "UTC"},
		{"integer_datetimes", "on"},
		{"standard_conforming_strings", "on"},
	} {
		body := append(pgCString(kv[0]), pgCString(kv[1])...)
		writePGMessage(w, 'S', body) // ParameterStatus
	}
	writePGMessage(w, 'K', append(pgInt32(nil, 1234), pgInt32(nil, 5678)...)) // BackendKeyData
	writePGMessage(w, 'Z', []byte{'I'})                                       // ReadyForQuery
	if err := w.Flush(); err != nil {
		return
	}

	statements := map[string]string{}
	portals := map[string]string{}
	for {
		typ, body, err := readPGMessage(r)
		if err != nil {
			return
		}
		switch typ {
		case 'Q': // simple query
			q, _ := pgReadCString(body)
			s.simpleQuery(w, q)
		case 'P': // Parse
			name, rest := pgReadCString(body)
			q, _ := pgReadCString(rest)
			statements[name] = q
			writePGMessage(w, '1', nil) // ParseComplete
		case 'D': // Describe (statement or portal)
			kind := body[0]
			name, _ := pgReadCString(body[1:])
			q := statements[name]
			if kind == 'P' {
				q = portals[name]
			}
			writePGMessage(w, 't', []byte{0, 0}) // ParameterDescription: no params
			if pgIsRead(q) {
				writePGMessage(w, 'T', pgRowDescription(s.cfg.columns, s.cfg.columnOIDs))
			} else {
				writePGMessage(w, 'n', nil) // NoData
			}
		case 'B': // Bind
			portal, rest := pgReadCString(body)
			stmt, _ := pgReadCString(rest)
			portals[portal] = statements[stmt]
			writePGMessage(w, '2', nil) // BindComplete
		case 'E': // Execute
			portal, _ := pgReadCString(body)
			s.execute(w, portals[portal])
		case 'S': // Sync
			writePGMessage(w, 'Z', []byte{'I'})
		case 'H': // Flush
		case 'C': // Close
			writePGMessage(w, '3', nil) // CloseComplete
		case 'X': // Terminate
			return
		}
		if err := w.Flush(); err != nil {
			return
		}
	}
}

func (s *fakePostgresServer) simpleQuery(w *bufio.Writer, q string) {
	trimmed := strings.TrimSpace(q)
	if trimmed == "" || strings.HasPrefix(trimmed, "--") {
		writePGMessage(w, 'I', nil) // EmptyQueryResponse (e.g. the ping query)
		writePGMessage(w, 'Z', []byte{'I'})
		return
	}
	if s.cfg.errText != "" {
		writePGMessage(w, 'E', pgErrorResponse(s.cfg.errText))
		writePGMessage(w, 'Z', []byte{'I'})
		return
	}
	if pgIsRead(q) {
		writePGMessage(w, 'T', pgRowDescription(s.cfg.columns, s.cfg.columnOIDs))
		for _, row := range s.cfg.rows {
			writePGMessage(w, 'D', pgDataRow(row))
		}
	}
	writePGMessage(w, 'C', pgCString(s.cfg.tag)) // CommandComplete
	writePGMessage(w, 'Z', []byte{'I'})
}

func (s *fakePostgresServer) execute(w *bufio.Writer, q string) {
	if s.cfg.errText != "" {
		writePGMessage(w, 'E', pgErrorResponse(s.cfg.errText))
		return
	}
	if pgIsRead(q) {
		for _, row := range s.cfg.rows {
			writePGMessage(w, 'D', pgDataRow(row))
		}
	}
	if s.cfg.errAfterRows != "" {
		writePGMessage(w, 'E', pgErrorResponse(s.cfg.errAfterRows))
		return
	}
	writePGMessage(w, 'C', pgCString(s.cfg.tag))
}

// pgIsRead mirrors the production read-statement classification but stays
// independent so a bug there cannot silently change the fake's behaviour.
func pgIsRead(q string) bool {
	upper := strings.ToUpper(strings.TrimSpace(q))
	for _, prefix := range []string{"SELECT", "WITH", "SHOW", "EXPLAIN", "DESCRIBE", "DESC ", "VALUES", "TABLE ", "PRAGMA"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

func readPGMessage(r *bufio.Reader) (byte, []byte, error) {
	typ, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(lenBuf[:])) - 4
	if n < 0 || n > 1<<20 {
		return 0, nil, fmt.Errorf("invalid message length %d", n)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return typ, body, nil
}

func writePGMessage(w io.Writer, typ byte, body []byte) {
	buf := make([]byte, 1+4+len(body))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:], uint32(4+len(body)))
	copy(buf[5:], body)
	_, _ = w.Write(buf)
}

func pgReadCString(b []byte) (string, []byte) {
	for i, c := range b {
		if c == 0 {
			return string(b[:i]), b[i+1:]
		}
	}
	return string(b), nil
}

func pgCString(s string) []byte { return append([]byte(s), 0) }

func pgInt16(b []byte, v int16) []byte { return binary.BigEndian.AppendUint16(b, uint16(v)) }

func pgInt32(b []byte, v int32) []byte { return binary.BigEndian.AppendUint32(b, uint32(v)) }

func pgRowDescription(columns []string, oids []uint32) []byte {
	b := pgInt16(nil, int16(len(columns)))
	for i, name := range columns {
		oid := uint32(25) // text by default
		if i < len(oids) {
			oid = oids[i]
		}
		b = append(b, pgCString(name)...)
		b = pgInt32(b, 0)          // table OID
		b = pgInt16(b, 0)          // column attribute
		b = pgInt32(b, int32(oid)) // type OID
		b = pgInt16(b, -1)         // type size
		b = pgInt32(b, -1)         // type modifier
		b = pgInt16(b, 0)          // text format
	}
	return b
}

func pgDataRow(values []any) []byte {
	b := pgInt16(nil, int16(len(values)))
	for _, v := range values {
		if v == nil {
			b = pgInt32(b, -1)
			continue
		}
		s := fmt.Sprint(v)
		b = pgInt32(b, int32(len(s)))
		b = append(b, s...)
	}
	return b
}

func pgErrorResponse(msg string) []byte {
	var b []byte
	for _, field := range []struct {
		code byte
		val  string
	}{
		{'S', "ERROR"},
		{'V', "ERROR"},
		{'C', "42601"},
		{'M', msg},
	} {
		b = append(b, field.code)
		b = append(b, pgCString(field.val)...)
	}
	return append(b, 0)
}

func TestQuerySQLReadAndExec(t *testing.T) {
	srv := startFakePostgres(t, fakePostgres{
		columns: []string{"id", "name"},
		rows:    [][]any{{"1", "alice"}, {"2", nil}},
		tag:     "SELECT 2",
	})
	host, port := srv.hostPort(t)
	cfg := connConfig{Engine: "postgres", Host: host, Port: port, User: "postgres", Database: "postgres"}

	res, err := querySQL(context.Background(), cfg, plugin.QueryRequest{Query: "SELECT id, name FROM users"})
	if err != nil {
		t.Fatalf("querySQL read: %v", err)
	}
	if len(res.Columns) != 2 || res.Columns[0] != "id" || res.Columns[1] != "name" {
		t.Errorf("unexpected columns: %v", res.Columns)
	}
	if len(res.Rows) != 2 || res.Truncated {
		t.Fatalf("unexpected rows: %+v", res)
	}
	if res.Rows[0][0] != "1" || res.Rows[0][1] != "alice" || res.Rows[1][1] != nil {
		t.Errorf("unexpected row values: %v", res.Rows)
	}

	// The row limit truncates the result and stops reading.
	res, err = querySQL(context.Background(), cfg, plugin.QueryRequest{Query: "SELECT id, name FROM users", Limit: 1})
	if err != nil {
		t.Fatalf("querySQL read with limit: %v", err)
	}
	if len(res.Rows) != 1 || !res.Truncated {
		t.Errorf("expected a truncated single row, got %+v", res)
	}

	// A custom DialFunc is used for the pgx connector.
	cfg.DialFunc = srv.dialer
	if _, err := querySQL(context.Background(), cfg, plugin.QueryRequest{Query: "SELECT id FROM users"}); err != nil {
		t.Fatalf("querySQL with dialer: %v", err)
	}
	cfg.DialFunc = nil

	execSrv := startFakePostgres(t, fakePostgres{tag: "UPDATE 1"})
	host, port = execSrv.hostPort(t)
	res, err = querySQL(context.Background(), connConfig{Engine: "postgres", Host: host, Port: port}, plugin.QueryRequest{Query: "UPDATE users SET name = 'x'"})
	if err != nil {
		t.Fatalf("querySQL exec: %v", err)
	}
	if res.Affected != 1 || res.Raw != "1 row(s) affected" {
		t.Errorf("unexpected exec result: %+v", res)
	}
}

func TestQuerySQLErrorBranches(t *testing.T) {
	failing := startFakePostgres(t, fakePostgres{errText: "relation does not exist"})
	host, port := failing.hostPort(t)
	cfg := connConfig{Engine: "postgres", Host: host, Port: port}

	if _, err := querySQL(context.Background(), cfg, plugin.QueryRequest{Query: "SELECT * FROM missing"}); err == nil {
		t.Error("expected a read error from the server")
	}
	if _, err := querySQL(context.Background(), cfg, plugin.QueryRequest{Query: "DELETE FROM missing"}); err == nil {
		t.Error("expected an exec error from the server")
	}

	// A server failure after the first row surfaces through rows.Err.
	broken := startFakePostgres(t, fakePostgres{
		columns:      []string{"only"},
		rows:         [][]any{{"a"}},
		errAfterRows: "connection reset by peer",
	})
	host, port = broken.hostPort(t)
	if _, err := querySQL(context.Background(), connConfig{Engine: "postgres", Host: host, Port: port}, plugin.QueryRequest{Query: "SELECT only FROM t"}); err == nil {
		t.Error("expected a rows.Err error after a mid-stream failure")
	}
}

func TestPluginQuerySQLSuccess(t *testing.T) {
	srv := startFakePostgres(t, fakePostgres{
		columns: []string{"answer"},
		rows:    [][]any{{"42"}},
		tag:     "SELECT 1",
	})
	host, port := srv.hostPort(t)

	res, err := New().Query(context.Background(), fakeRunner{}, plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{
			"postgres_host": host,
			"postgres_port": fmt.Sprint(port),
		},
	}, plugin.QueryRequest{Engine: "postgres", Query: "SELECT answer"})
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if res.Engine != "postgres" || res.Driver != DriverName || res.Fallback != "" {
		t.Errorf("unexpected result metadata: %+v", res)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != "42" {
		t.Errorf("unexpected rows: %v", res.Rows)
	}
	if res.DurationMs < 0 {
		t.Errorf("negative duration: %d", res.DurationMs)
	}
}
