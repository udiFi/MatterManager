package web

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// WebSocket endpoint /api/ws.
//
// It is implemented on the standard library (RFC 6455): the HTTP connection is
// hijacked, the handshake is answered manually and frames are parsed and
// serialised here. Server-to-client frames are always text JSON documents:
//
//	{"type":"hello","ts":...,"version":"...","actor":{...},"commands":[...]}
//	{"type":"pong","ts":...}
//	{"type":"state","topic":"...","exists":true,"entry":{"value":...,"ts":...}}
//	{"type":"error","error":"..."}
//	{"type":"<hub event>","data":...,"ts":...}
//
// Clients send JSON commands: {"type":"ping"} (alias {"command":...}),
// {"type":"state","topic":"..."} (or {"type":"state","limit":N} for a
// snapshot) and {"type":"topics","pattern":"router.*"}.

const (
	wsGUID       = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxMessage = 1 << 20 // 1 MiB assembled message
	wsPingPeriod = 30 * time.Second
	wsPongWait   = 90 * time.Second
	wsWriteWait  = 10 * time.Second
)

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA
)

// wsProtocolError is a frame-level error that must be reported to the peer
// with a close frame carrying Code.
type wsProtocolError struct {
	Code   uint16
	Reason string
}

func (e *wsProtocolError) Error() string { return e.Reason }

func wsProtoErr(code uint16, format string, args ...any) error {
	return &wsProtocolError{Code: code, Reason: fmt.Sprintf(format, args...)}
}

// wsAcceptKey computes Sec-WebSocket-Accept from Sec-WebSocket-Key.
func wsAcceptKey(key string) string {
	sum := sha1.Sum([]byte(strings.TrimSpace(key) + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, value := range h.Values(name) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// wsPeer serialises writes to a hijacked connection. The reader goroutine and
// the event pump may both write, so every frame is written under writeMu.
type wsPeer struct {
	conn     net.Conn
	br       *bufio.Reader
	bw       *bufio.Writer
	writeMu  sync.Mutex
	closed   bool
	closeMu  sync.Mutex
	closeOut sync.Once
}

func (p *wsPeer) isClosed() bool {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	return p.closed
}

func (p *wsPeer) markClosed() {
	p.closeMu.Lock()
	p.closed = true
	p.closeMu.Unlock()
}

func (p *wsPeer) writeFrame(opcode byte, payload []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.isClosed() {
		return net.ErrClosed
	}
	var header [10]byte
	header[0] = 0x80 | (opcode & 0x0f) // FIN set, RSV clear
	n := 2
	switch {
	case len(payload) <= 125:
		header[1] = byte(len(payload))
	case len(payload) <= 0xFFFF:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(len(payload)))
		n = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(len(payload)))
		n = 10
	}
	_ = p.conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
	if _, err := p.bw.Write(header[:n]); err != nil {
		p.markClosed()
		return err
	}
	if len(payload) > 0 {
		if _, err := p.bw.Write(payload); err != nil {
			p.markClosed()
			return err
		}
	}
	if err := p.bw.Flush(); err != nil {
		p.markClosed()
		return err
	}
	return nil
}

func (p *wsPeer) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return p.writeFrame(wsOpText, data)
}

// writeClose sends a close frame at most once and marks the peer closed.
func (p *wsPeer) writeClose(code uint16, reason string) {
	p.closeOut.Do(func() {
		if len(reason) > 123 {
			reason = reason[:123]
		}
		payload := make([]byte, 2+len(reason))
		binary.BigEndian.PutUint16(payload[:2], code)
		copy(payload[2:], reason)
		_ = p.writeFrame(wsOpClose, payload)
		p.markClosed()
	})
}

// readWSFrame reads one complete frame from the client. All client frames must
// be masked; control frames must be short and unfragmented.
func readWSFrame(br *bufio.Reader) (fin bool, opcode byte, payload []byte, err error) {
	var head [2]byte
	if _, err = io.ReadFull(br, head[:]); err != nil {
		return false, 0, nil, err
	}
	fin = head[0]&0x80 != 0
	if head[0]&0x70 != 0 {
		return false, 0, nil, wsProtoErr(1002, "reserved bits set")
	}
	opcode = head[0] & 0x0f
	masked := head[1]&0x80 != 0
	length := uint64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
		if length&(1<<63) != 0 {
			return false, 0, nil, wsProtoErr(1002, "invalid payload length")
		}
	}
	if !masked {
		return false, 0, nil, wsProtoErr(1002, "client frames must be masked")
	}
	control := opcode >= 0x8
	if control {
		if !fin {
			return false, 0, nil, wsProtoErr(1002, "fragmented control frame")
		}
		if length > 125 {
			return false, 0, nil, wsProtoErr(1002, "control frame too large")
		}
	}
	if length > wsMaxMessage {
		return false, 0, nil, wsProtoErr(1009, "message too big")
	}
	var mask [4]byte
	if _, err = io.ReadFull(br, mask[:]); err != nil {
		return false, 0, nil, err
	}
	if length > 0 {
		payload = make([]byte, int(length))
		if _, err = io.ReadFull(br, payload); err != nil {
			return false, 0, nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return fin, opcode, payload, nil
}

// handleWS upgrades the request and serves the event/command channel.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if !headerHasToken(r.Header, "Connection", "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		writeError(w, http.StatusBadRequest, "websocket upgrade required")
		return
	}
	if version := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")); version != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		writeError(w, http.StatusUpgradeRequired, "unsupported websocket version")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		writeError(w, http.StatusBadRequest, "Sec-WebSocket-Key is required")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && !s.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross-origin websocket rejected")
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		writeError(w, http.StatusInternalServerError, "connection cannot be hijacked")
		return
	}
	conn, bufrw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	// The HTTP server may have left deadlines on the socket.
	_ = conn.SetDeadline(time.Time{})

	peer := &wsPeer{conn: conn, br: bufrw.Reader, bw: bufrw.Writer}
	handshake := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + wsAcceptKey(key) + "\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteWait))
	if _, err := bufrw.WriteString(handshake); err != nil {
		_ = conn.Close()
		return
	}
	if err := bufrw.Flush(); err != nil {
		_ = conn.Close()
		return
	}

	events, cancelHub := s.hub.Subscribe()
	defer cancelHub()

	done := make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(done)
			peer.markClosed()
			_ = conn.Close()
		})
	}
	defer stop()

	// Greet the client before any hub event is pumped.
	if err := peer.writeJSON(map[string]any{
		"type":     "hello",
		"ts":       time.Now().UnixMilli(),
		"version":  s.opts.Version,
		"actor":    map[string]any{"name": actor.Name, "role": actor.Role, "via": actor.Via},
		"commands": []string{"ping", "state", "topics"},
	}); err != nil {
		return
	}

	// Single event pump: hub events, server pings and shutdown.
	go func() {
		ticker := time.NewTicker(wsPingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case ev, ok := <-events:
				if !ok {
					return
				}
				if err := peer.writeJSON(map[string]any{
					"type": ev.Type,
					"data": ev.Data,
					"ts":   time.Now().UnixMilli(),
				}); err != nil {
					stop()
					return
				}
			case <-ticker.C:
				if err := peer.writeFrame(wsOpPing, []byte("router-matter")); err != nil {
					stop()
					return
				}
			}
		}
	}()

	// Reader loop.
	var message []byte
	inMessage := false
	for {
		_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
		fin, opcode, payload, err := readWSFrame(peer.br)
		if err != nil {
			var protoErr *wsProtocolError
			if errors.As(err, &protoErr) {
				peer.writeClose(protoErr.Code, protoErr.Reason)
			}
			return
		}
		switch opcode {
		case wsOpPing:
			if err := peer.writeFrame(wsOpPong, payload); err != nil {
				return
			}
		case wsOpPong:
			// Deadline was refreshed before the read.
		case wsOpClose:
			code := uint16(1000)
			if len(payload) >= 2 {
				code = binary.BigEndian.Uint16(payload[:2])
			}
			peer.writeClose(code, "")
			return
		case wsOpBinary:
			peer.writeClose(1003, "binary frames are not supported")
			return
		case wsOpText, wsOpContinuation:
			if opcode == wsOpText {
				if inMessage {
					peer.writeClose(1002, "unexpected text frame inside a fragmented message")
					return
				}
				if fin {
					s.handleWSCommand(peer, payload, actor)
					continue
				}
				message = append(message[:0], payload...)
				inMessage = true
				continue
			}
			if !inMessage {
				peer.writeClose(1002, "unexpected continuation frame")
				return
			}
			if len(message)+len(payload) > wsMaxMessage {
				peer.writeClose(1009, "message too big")
				return
			}
			message = append(message, payload...)
			if fin {
				s.handleWSCommand(peer, message, actor)
				message = nil
				inMessage = false
			}
		default:
			peer.writeClose(1002, "unknown opcode")
			return
		}
	}
}

type wsCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Cmd     string `json:"cmd"`
	Topic   string `json:"topic"`
	Pattern string `json:"pattern"`
	Limit   int    `json:"limit"`
	ID      any    `json:"id,omitempty"`
}

func (s *Server) handleWSCommand(peer *wsPeer, raw []byte, _ platformActor) {
	var cmd wsCommand
	if err := json.Unmarshal(raw, &cmd); err != nil {
		_ = peer.writeJSON(map[string]any{"type": "error", "error": "invalid JSON: " + err.Error()})
		return
	}
	name := strings.ToLower(strings.TrimSpace(cmd.Type))
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(cmd.Command))
	}
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(cmd.Cmd))
	}
	reply := map[string]any{}
	switch name {
	case "ping":
		reply["type"] = "pong"
		reply["ts"] = time.Now().UnixMilli()
	case "state":
		reply["type"] = "state"
		if s.opts.Store == nil {
			reply["error"] = "state store is not available"
			break
		}
		topic := strings.TrimSpace(cmd.Topic)
		if topic != "" {
			entry, ok := s.opts.Store.Entry(topic)
			reply["topic"] = topic
			reply["exists"] = ok
			if ok {
				reply["entry"] = entry
			}
			break
		}
		limit := cmd.Limit
		if limit <= 0 {
			limit = 200
		}
		if limit > 1000 {
			limit = 1000
		}
		snapshot := s.opts.Store.Snapshot()
		topics := make([]string, 0, len(snapshot))
		for name := range snapshot {
			topics = append(topics, name)
		}
		sort.Strings(topics)
		total := len(topics)
		if len(topics) > limit {
			topics = topics[:limit]
		}
		entries := make(map[string]any, len(topics))
		for _, name := range topics {
			entries[name] = snapshot[name]
		}
		reply["entries"] = entries
		reply["total"] = total
		reply["truncated"] = total > len(topics)
	case "topics":
		reply["type"] = "topics"
		if s.opts.Store == nil {
			reply["error"] = "state store is not available"
			break
		}
		pattern := strings.TrimSpace(cmd.Pattern)
		topics := s.opts.Store.Topics(pattern)
		sort.Strings(topics)
		reply["pattern"] = pattern
		reply["topics"] = topics
	default:
		reply["type"] = "error"
		reply["error"] = "unknown command"
		if name != "" {
			reply["error"] = "unknown command: " + name
		}
	}
	if cmd.ID != nil {
		reply["id"] = cmd.ID
	}
	_ = peer.writeJSON(reply)
}
