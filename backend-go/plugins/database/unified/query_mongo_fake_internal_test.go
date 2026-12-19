package unified

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Minimal MongoDB wire-protocol constants. The driver performs its first
// handshake with the legacy OP_QUERY message and switches to OP_MSG afterwards.
const (
	mongoOpReply int32 = 1
	mongoOpQuery int32 = 2004
	mongoOpMsg   int32 = 2013
)

// fakeMongo is a minimal in-process MongoDB server: it decodes the handshake
// and command documents and answers with BSON built by the test handler. It
// speaks just enough of the protocol for the Go driver to connect, ping and
// run commands, which lets the queryMongo paths run offline.
type fakeMongo struct {
	ln      net.Listener
	handler func(cmd bson.D) bson.D
	wg      sync.WaitGroup
}

func startFakeMongo(t *testing.T, handler func(cmd bson.D) bson.D) *fakeMongo {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake mongo: %v", err)
	}
	s := &fakeMongo{ln: ln, handler: handler}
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
				s.serve(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *fakeMongo) hostPort(t *testing.T) (string, int) {
	t.Helper()
	addr, ok := s.ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("expected a TCP listener, got %T", s.ln.Addr())
	}
	return "127.0.0.1", addr.Port
}

func (s *fakeMongo) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	for {
		opCode, requestID, body, err := readMongoMessage(r)
		if err != nil {
			return
		}
		var (
			cmd   bson.D
			reply bson.D
		)
		switch opCode {
		case mongoOpQuery:
			cmd, err = mongoQueryDocument(body)
		case mongoOpMsg:
			cmd, err = mongoMsgDocument(body)
		default:
			return
		}
		if err != nil {
			return
		}
		reply = defaultMongoReply(cmd)
		if s.handler != nil {
			if scripted := s.handler(cmd); scripted != nil {
				reply = scripted
			}
		}
		if opCode == mongoOpQuery {
			err = writeMongoReply(w, requestID, reply)
		} else {
			err = writeMongoMsg(w, requestID, reply)
		}
		if err != nil {
			return
		}
		if err := w.Flush(); err != nil {
			return
		}
	}
}

// defaultMongoReply answers the handshake and the bookkeeping commands the
// driver sends on its own; test handlers override the rest.
func defaultMongoReply(cmd bson.D) bson.D {
	name := ""
	if len(cmd) > 0 {
		name = cmd[0].Key
	}
	switch name {
	case "isMaster", "ismaster", "hello":
		return bson.D{
			{Key: "ok", Value: int32(1)},
			{Key: "ismaster", Value: true},
			{Key: "isWritablePrimary", Value: true},
			{Key: "minWireVersion", Value: int32(0)},
			{Key: "maxWireVersion", Value: int32(17)},
			{Key: "connectionId", Value: int32(1)},
			{Key: "readOnly", Value: false},
		}
	case "ping", "endSessions", "killCursors", "buildInfo":
		return bson.D{{Key: "ok", Value: int32(1)}}
	}
	return bson.D{{Key: "ok", Value: int32(1)}}
}

// mongoCursorReply builds the cursor-shaped reply the driver expects from
// find, aggregate and listCollections.
func mongoCursorReply(ns string, batch bson.A) bson.D {
	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: int64(0)},
			{Key: "ns", Value: ns},
			{Key: "firstBatch", Value: batch},
		}},
		{Key: "ok", Value: int32(1)},
	}
}

// mongoErrorReply is an ok:0 command failure, which the driver turns into an
// error for the caller.
func mongoErrorReply(msg string) bson.D {
	return bson.D{
		{Key: "ok", Value: int32(0)},
		{Key: "errmsg", Value: msg},
		{Key: "code", Value: int32(123)},
	}
}

func readMongoMessage(r *bufio.Reader) (opCode, requestID int32, body []byte, err error) {
	var header [16]byte
	if _, err = io.ReadFull(r, header[:]); err != nil {
		return 0, 0, nil, err
	}
	msgLen := int32(binary.LittleEndian.Uint32(header[0:4]))
	requestID = int32(binary.LittleEndian.Uint32(header[4:8]))
	opCode = int32(binary.LittleEndian.Uint32(header[12:16]))
	if msgLen < 16 || msgLen > 1<<20 {
		return 0, 0, nil, fmt.Errorf("invalid mongo message length %d", msgLen)
	}
	body = make([]byte, msgLen-16)
	if _, err = io.ReadFull(r, body); err != nil {
		return 0, 0, nil, err
	}
	return opCode, requestID, body, nil
}

// mongoQueryDocument decodes an OP_QUERY body: flags, namespace cstring, skip,
// return and the query document.
func mongoQueryDocument(body []byte) (bson.D, error) {
	if len(body) < 12 {
		return nil, io.ErrUnexpectedEOF
	}
	rest := body[4:]
	nul := bytes.IndexByte(rest, 0)
	if nul < 0 || len(rest) < nul+1+8 {
		return nil, fmt.Errorf("malformed OP_QUERY body")
	}
	rest = rest[nul+1+8:]
	var doc bson.D
	if err := bson.Unmarshal(rest, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// mongoMsgDocument decodes the first kind-0 section of an OP_MSG body.
func mongoMsgDocument(body []byte) (bson.D, error) {
	if len(body) < 5 {
		return nil, io.ErrUnexpectedEOF
	}
	rest := body[4:] // flag bits
	for len(rest) > 0 {
		kind := rest[0]
		rest = rest[1:]
		switch kind {
		case 0:
			if len(rest) < 4 {
				return nil, io.ErrUnexpectedEOF
			}
			n := int(binary.LittleEndian.Uint32(rest[:4]))
			if n < 5 || n > len(rest) {
				return nil, fmt.Errorf("invalid mongo document length %d", n)
			}
			var doc bson.D
			if err := bson.Unmarshal(rest[:n], &doc); err != nil {
				return nil, err
			}
			return doc, nil
		case 1:
			if len(rest) < 4 {
				return nil, io.ErrUnexpectedEOF
			}
			size := int(binary.LittleEndian.Uint32(rest[:4]))
			if size < 4 || size > len(rest) {
				return nil, fmt.Errorf("invalid mongo document sequence length %d", size)
			}
			rest = rest[size:]
		default:
			return nil, fmt.Errorf("unsupported mongo section kind %d", kind)
		}
	}
	return nil, io.ErrUnexpectedEOF
}

func writeMongoHeader(w io.Writer, msgLen, requestID, responseTo, opCode int32) error {
	var header [16]byte
	binary.LittleEndian.PutUint32(header[0:4], uint32(msgLen))
	binary.LittleEndian.PutUint32(header[4:8], uint32(requestID))
	binary.LittleEndian.PutUint32(header[8:12], uint32(responseTo))
	binary.LittleEndian.PutUint32(header[12:16], uint32(opCode))
	_, err := w.Write(header[:])
	return err
}

func writeMongoReply(w io.Writer, responseTo int32, doc bson.D) error {
	payload, err := bson.Marshal(doc)
	if err != nil {
		return err
	}
	var body []byte
	body = binary.LittleEndian.AppendUint32(body, 0) // response flags
	body = binary.LittleEndian.AppendUint64(body, 0) // cursor id
	body = binary.LittleEndian.AppendUint32(body, 0) // starting from
	body = binary.LittleEndian.AppendUint32(body, 1) // number returned
	body = append(body, payload...)
	if err := writeMongoHeader(w, int32(16+len(body)), 1, responseTo, mongoOpReply); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}

func writeMongoMsg(w io.Writer, responseTo int32, doc bson.D) error {
	payload, err := bson.Marshal(doc)
	if err != nil {
		return err
	}
	var body []byte
	body = binary.LittleEndian.AppendUint32(body, 0) // flag bits
	body = append(body, 0)                           // section kind 0
	body = append(body, payload...)
	if err := writeMongoHeader(w, int32(16+len(body)), 1, responseTo, mongoOpMsg); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}
