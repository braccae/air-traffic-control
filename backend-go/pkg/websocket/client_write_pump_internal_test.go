package websocket

import (
	"bufio"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"
)

// pipeHijacker lets the package upgrader run over a net.Pipe, so a test
// controls both ends of a real websocket connection without a listener.
type pipeHijacker struct {
	conn net.Conn
	rw   *bufio.ReadWriter
}

func (w *pipeHijacker) Header() http.Header                          { return http.Header{} }
func (w *pipeHijacker) Write(p []byte) (int, error)                  { return w.rw.Write(p) }
func (w *pipeHijacker) WriteHeader(int)                              {}
func (w *pipeHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.conn, w.rw, nil }

// writePump has to count a NextWriter failure: once the peer is gone and the
// connection's sticky write error is set, the next queued message fails before
// a writer is returned.
func TestWritePumpCountsNextWriterError(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })

	clientCh := make(chan *gorilla.Conn, 1)
	go func() {
		u, _ := url.Parse("ws://pipe.local/ws")
		ws, _, err := gorilla.NewClient(clientConn, u, nil, 0, 0)
		if err != nil {
			clientCh <- nil
			return
		}
		clientCh <- ws
	}()

	br := bufio.NewReader(serverConn)
	req, err := http.ReadRequest(br)
	if err != nil {
		t.Fatalf("reading handshake request: %v", err)
	}
	rw := bufio.NewReadWriter(br, bufio.NewWriter(serverConn))
	serverWS, err := upgrader.Upgrade(&pipeHijacker{conn: serverConn, rw: rw}, req, nil)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	t.Cleanup(func() { _ = serverWS.Close() })

	var clientWS *gorilla.Conn
	select {
	case clientWS = <-clientCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out during websocket handshake")
	}
	if clientWS == nil {
		t.Fatal("client websocket handshake failed")
	}
	_ = clientWS.Close() // the peer is gone, so the next server write fails

	// Poison the connection's sticky write error with an oversized frame.
	w, err := serverWS.NextWriter(gorilla.TextMessage)
	if err != nil {
		t.Fatalf("NextWriter before poisoning: %v", err)
	}
	if _, err := w.Write(make([]byte, 1<<16)); err == nil {
		t.Fatal("expected the oversized write to fail on a closed pipe")
	}

	h := NewHub()
	c := &Client{hub: h, conn: serverWS, send: make(chan []byte, 4)}
	pumpDone := make(chan struct{})
	go func() {
		c.writePump()
		close(pumpDone)
	}()
	c.send <- []byte("this message must hit the NextWriter error")

	select {
	case <-pumpDone:
	case <-time.After(3 * time.Second):
		t.Fatal("writePump did not return after the NextWriter error")
	}
	if got := h.metrics.ConnectionErrors.Load(); got != 1 {
		t.Fatalf("connection_errors = %d, want 1", got)
	}
}
