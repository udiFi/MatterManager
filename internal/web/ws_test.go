package web

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// wsTestTimeout is generous on purpose: the full suite runs many listeners
// and clients, and a tight deadline made the handshake test flaky on loaded
// machines. Negative tests still finish immediately because the server closes
// the connection explicitly.
const wsTestTimeout = 10 * time.Second

// wsTestFrame is one frame read from the server.
type wsTestFrame struct {
	fin     bool
	opcode  byte
	payload []byte
}

// wsTestConn is a raw RFC 6455 client used to exercise the stdlib WebSocket
// implementation without depending on a third-party client library.
type wsTestConn struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
}

// wsDial opens a TCP connection, sends an upgrade request and parses the HTTP
// response by hand. On any status other than 101 the connection is closed and
// the client is nil. The request uses the RFC 6455 example key, so a correct
// server must answer with the RFC example accept value.
//
// omit can drop individual handshake headers by canonical name ("Connection",
// "Upgrade", "Version", "Key"). A "Sec-WebSocket-Version" entry in headers
// overrides the default version 13.
func wsDial(t *testing.T, serverURL string, headers map[string]string, omit map[string]bool) (*wsTestConn, int, http.Header) {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, wsTestTimeout)
	if err != nil {
		t.Fatalf("dial %s: %v", u.Host, err)
	}

	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	version := "13"
	if v, ok := headers["Sec-WebSocket-Version"]; ok {
		version = v
	}
	var b strings.Builder
	b.WriteString("GET /api/ws HTTP/1.1\r\n")
	b.WriteString("Host: " + u.Host + "\r\n")
	if !omit["Connection"] {
		b.WriteString("Connection: Upgrade\r\n")
	}
	if !omit["Upgrade"] {
		b.WriteString("Upgrade: websocket\r\n")
	}
	if !omit["Version"] {
		b.WriteString("Sec-WebSocket-Version: " + version + "\r\n")
	}
	if !omit["Key"] {
		b.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
	}
	for k, v := range headers {
		if strings.EqualFold(k, "Sec-WebSocket-Version") {
			continue // already written above
		}
		b.WriteString(k + ": " + v + "\r\n")
	}
	b.WriteString("\r\n")

	_ = conn.SetDeadline(time.Now().Add(wsTestTimeout))
	if _, err := io.WriteString(conn, b.String()); err != nil {
		_ = conn.Close()
		t.Fatalf("write upgrade request: %v", err)
	}

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read status line: %v", err)
	}
	fields := strings.Fields(statusLine)
	if len(fields) < 2 {
		_ = conn.Close()
		t.Fatalf("malformed status line %q", statusLine)
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil {
		_ = conn.Close()
		t.Fatalf("malformed status code in %q", statusLine)
	}
	respHeader := http.Header{}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			t.Fatalf("read response headers: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if i := strings.IndexByte(line, ':'); i > 0 {
			respHeader.Add(strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]))
		}
	}
	_ = conn.SetDeadline(time.Time{})
	if code != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, code, respHeader
	}
	if got := respHeader.Get("Sec-WebSocket-Accept"); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		_ = conn.Close()
		t.Fatalf("Sec-WebSocket-Accept = %q, want RFC 6455 example value", got)
	}
	if !strings.EqualFold(respHeader.Get("Upgrade"), "websocket") {
		_ = conn.Close()
		t.Fatalf("Upgrade response header = %q, want websocket", respHeader.Get("Upgrade"))
	}
	if !headerHasToken(respHeader, "Connection", "Upgrade") {
		_ = conn.Close()
		t.Fatalf("Connection response header = %q, want Upgrade", respHeader.Get("Connection"))
	}
	c := &wsTestConn{t: t, conn: conn, br: br}
	t.Cleanup(func() { _ = conn.Close() })
	return c, code, respHeader
}

// writeFrame serialises one client frame. Client frames are normally masked;
// masked=false is used to test protocol enforcement.
func (c *wsTestConn) writeFrame(fin bool, opcode byte, payload []byte, masked bool) error {
	b0 := opcode & 0x0f
	if fin {
		b0 |= 0x80
	}
	maskBit := byte(0)
	if masked {
		maskBit = 0x80
	}
	out := make([]byte, 0, 14+len(payload))
	out = append(out, b0)
	switch n := len(payload); {
	case n <= 125:
		out = append(out, maskBit|byte(n))
	case n <= 0xFFFF:
		out = append(out, maskBit|126, byte(n>>8), byte(n))
	default:
		out = append(out, maskBit|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		out = append(out, ext[:]...)
	}
	if masked {
		var mask [4]byte
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		out = append(out, mask[:]...)
		start := len(out)
		out = append(out, payload...)
		for i := range payload {
			out[start+i] ^= mask[i%4]
		}
	} else {
		out = append(out, payload...)
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsTestTimeout))
	_, err := c.conn.Write(out)
	return err
}

// writeRaw sends bytes without a frame wrapper.
func (c *wsTestConn) writeRaw(raw []byte) error {
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsTestTimeout))
	_, err := c.conn.Write(raw)
	return err
}

func (c *wsTestConn) mustWriteFrame(fin bool, opcode byte, payload []byte, masked bool) {
	c.t.Helper()
	if err := c.writeFrame(fin, opcode, payload, masked); err != nil {
		c.t.Fatalf("write ws frame: %v", err)
	}
}

func (c *wsTestConn) mustWriteRaw(raw []byte) {
	c.t.Helper()
	if err := c.writeRaw(raw); err != nil {
		c.t.Fatalf("write raw bytes: %v", err)
	}
}

func (c *wsTestConn) writeJSON(v any) {
	c.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("marshal ws command: %v", err)
	}
	c.mustWriteFrame(true, wsOpText, data, true)
}

// readFrame reads one server frame and checks the framing invariants every
// server-to-client frame must satisfy: no RSV bits and never masked.
func (c *wsTestConn) readFrame(timeout time.Duration) (wsTestFrame, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	var head [2]byte
	if _, err := io.ReadFull(c.br, head[:]); err != nil {
		return wsTestFrame{}, err
	}
	if head[0]&0x70 != 0 {
		return wsTestFrame{}, fmt.Errorf("server frame has reserved bits set: first byte 0x%02x", head[0])
	}
	f := wsTestFrame{fin: head[0]&0x80 != 0, opcode: head[0] & 0x0f}
	if head[1]&0x80 != 0 {
		return wsTestFrame{}, fmt.Errorf("server frame must not be masked")
	}
	length := uint64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return wsTestFrame{}, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return wsTestFrame{}, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 8<<20 {
		return wsTestFrame{}, fmt.Errorf("server announced an implausibly large frame: %d bytes", length)
	}
	if length > 0 {
		f.payload = make([]byte, int(length))
		if _, err := io.ReadFull(c.br, f.payload); err != nil {
			return wsTestFrame{}, err
		}
	}
	return f, nil
}

// readJSON returns the next text JSON message. Server pings are answered with
// pongs; interleaved pongs are skipped.
func (c *wsTestConn) readJSON() map[string]any {
	c.t.Helper()
	deadline := time.Now().Add(wsTestTimeout)
	for {
		f, err := c.readFrame(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("read ws frame while waiting for a message: %v", err)
		}
		switch f.opcode {
		case wsOpPing:
			if err := c.writeFrame(true, wsOpPong, f.payload, true); err != nil {
				c.t.Fatalf("reply to server ping: %v", err)
			}
		case wsOpPong:
			// Interleaved pong: not a JSON message.
		case wsOpText:
			if !f.fin {
				c.t.Fatalf("server sent a fragmented text message")
			}
			var out map[string]any
			if err := json.Unmarshal(f.payload, &out); err != nil {
				c.t.Fatalf("decode server JSON %q: %v", truncate(string(f.payload), 300), err)
			}
			return out
		case wsOpClose:
			code, reason := closePayload(f.payload)
			c.t.Fatalf("unexpected close frame (code %d, reason %q) while waiting for a message", code, reason)
		default:
			c.t.Fatalf("unexpected server frame opcode 0x%x", f.opcode)
		}
	}
}

// readClose waits for a close frame and returns its code and reason.
func (c *wsTestConn) readClose() (uint16, string) {
	c.t.Helper()
	deadline := time.Now().Add(wsTestTimeout)
	for {
		f, err := c.readFrame(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("waiting for close frame: %v", err)
		}
		switch f.opcode {
		case wsOpPing, wsOpPong:
			continue
		case wsOpText:
			c.t.Fatalf("unexpected text frame before close: %s", truncate(string(f.payload), 200))
		case wsOpClose:
			return closePayload(f.payload)
		default:
			c.t.Fatalf("unexpected frame opcode 0x%x before close", f.opcode)
		}
	}
}

func closePayload(payload []byte) (uint16, string) {
	if len(payload) < 2 {
		return 0, ""
	}
	return binary.BigEndian.Uint16(payload[:2]), string(payload[2:])
}

func expectCode(t *testing.T, r apiResponse, want int) {
	t.Helper()
	if r.code != want {
		t.Fatalf("status = %d, want %d; body: %s", r.code, want, truncate(string(r.body), 400))
	}
}

func wsAuthHeader() map[string]string {
	return map[string]string{"Authorization": "Bearer " + testMasterToken}
}

// expectHello reads and validates the greeting the server sends right after
// the handshake.
func expectHello(t *testing.T, c *wsTestConn, role, via, name string) map[string]any {
	t.Helper()
	msg := c.readJSON()
	if msg["type"] != "hello" {
		t.Fatalf("first ws message = %v, want hello", msg)
	}
	if msg["version"] != "test-version" {
		t.Errorf("hello.version = %v, want test-version", msg["version"])
	}
	if _, ok := msg["ts"].(float64); !ok {
		t.Errorf("hello.ts = %v (%T), want a number", msg["ts"], msg["ts"])
	}
	actor := asMap(t, msg["actor"], "hello.actor")
	if actor["role"] != role || actor["via"] != via || actor["name"] != name {
		t.Errorf("hello.actor = %v, want role=%s via=%s name=%s", actor, role, via, name)
	}
	cmds := stringSlice(t, msg["commands"], "hello.commands")
	want := []string{"ping", "state", "topics"}
	if strings.Join(cmds, ",") != strings.Join(want, ",") {
		t.Errorf("hello.commands = %v, want %v", cmds, want)
	}
	return msg
}

func stringSlice(t *testing.T, v any, what string) []string {
	t.Helper()
	items := asSlice(t, v, what)
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("%s contains non-string %T: %v", what, item, item)
		}
		out = append(out, s)
	}
	return out
}

func connectWSMaster(t *testing.T, env *platformEnv) *wsTestConn {
	t.Helper()
	c, code, _ := wsDial(t, env.ts.URL, wsAuthHeader(), nil)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("master handshake status = %d, want 101", code)
	}
	expectHello(t, c, "admin", "token", "token")
	return c
}

func TestWSAcceptKeyAndHeaderTokens(t *testing.T) {
	// RFC 6455 section 1.3 example.
	if got := wsAcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Errorf("wsAcceptKey(RFC example) = %q", got)
	}
	if got := wsAcceptKey("  dGhlIHNhbXBsZSBub25jZQ==  "); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Errorf("wsAcceptKey does not trim the key: %q", got)
	}

	h := http.Header{}
	h.Add("Connection", "keep-alive, Upgrade")
	h.Add("Connection", "close")
	if !headerHasToken(h, "Connection", "upgrade") {
		t.Error("headerHasToken missed a token in a comma-separated header")
	}
	if !headerHasToken(h, "Connection", "CLOSE") {
		t.Error("headerHasToken is case-sensitive")
	}
	if headerHasToken(h, "Connection", "websocket") {
		t.Error("headerHasToken matched a token that is not present")
	}
	if headerHasToken(http.Header{}, "Connection", "upgrade") {
		t.Error("headerHasToken matched on an empty header set")
	}
	if headerHasToken(h, "Upgrade", "upgrade") {
		t.Error("headerHasToken matched the wrong header name")
	}
}

func TestWSHandshakeAndRBAC(t *testing.T) {
	env := newPlatformEnv(t, nil)
	viewerID, viewerKey := env.createKey("ws-viewer", "viewer")

	// Missing credentials are rejected before any upgrade.
	if _, code, _ := wsDial(t, env.ts.URL, nil, nil); code != http.StatusUnauthorized {
		t.Errorf("no credentials: status = %d, want 401", code)
	}
	// Unknown API keys are rejected as well.
	if _, code, _ := wsDial(t, env.ts.URL, map[string]string{"X-API-Key": "rmk_unknown"}, nil); code != http.StatusUnauthorized {
		t.Errorf("unknown API key: status = %d, want 401", code)
	}

	// Handshake validation errors with valid credentials.
	auth := wsAuthHeader()
	if _, code, _ := wsDial(t, env.ts.URL, auth, map[string]bool{"Upgrade": true}); code != http.StatusBadRequest {
		t.Errorf("missing Upgrade header: status = %d, want 400", code)
	}
	if _, code, _ := wsDial(t, env.ts.URL, auth, map[string]bool{"Connection": true}); code != http.StatusBadRequest {
		t.Errorf("missing Connection: Upgrade header: status = %d, want 400", code)
	}
	if _, code, _ := wsDial(t, env.ts.URL, auth, map[string]bool{"Version": true}); code != http.StatusUpgradeRequired {
		t.Errorf("missing Sec-WebSocket-Version: status = %d, want 426", code)
	}
	if _, code, hdr := wsDial(t, env.ts.URL, auth, map[string]bool{"Version": true}); code == http.StatusUpgradeRequired && hdr.Get("Sec-WebSocket-Version") != "13" {
		t.Errorf("426 response advertises version %q, want 13", hdr.Get("Sec-WebSocket-Version"))
	}
	badVersion := wsAuthHeader()
	badVersion["Sec-WebSocket-Version"] = "8"
	if _, code, hdr := wsDial(t, env.ts.URL, badVersion, nil); code != http.StatusUpgradeRequired || hdr.Get("Sec-WebSocket-Version") != "13" {
		t.Errorf("version 8: status = %d, advertised %q; want 426 with version 13", code, hdr.Get("Sec-WebSocket-Version"))
	}
	if _, code, _ := wsDial(t, env.ts.URL, auth, map[string]bool{"Key": true}); code != http.StatusBadRequest {
		t.Errorf("missing Sec-WebSocket-Key: status = %d, want 400", code)
	}

	// Origin checks apply to the WebSocket handshake (platform() only
	// enforces same-origin on state-changing methods).
	evil := wsAuthHeader()
	evil["Origin"] = "http://evil.example"
	if _, code, _ := wsDial(t, env.ts.URL, evil, nil); code != http.StatusForbidden {
		t.Errorf("cross-origin handshake: status = %d, want 403", code)
	}
	same := wsAuthHeader()
	same["Origin"] = env.ts.URL
	c, code, _ := wsDial(t, env.ts.URL, same, nil)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("same-origin handshake: status = %d, want 101", code)
	}
	expectHello(t, c, "admin", "token", "token")

	// A viewer API key may open the read-only event channel.
	cViewer, code, _ := wsDial(t, env.ts.URL, map[string]string{"X-API-Key": viewerKey}, nil)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("viewer key handshake: status = %d, want 101", code)
	}
	hello := expectHello(t, cViewer, "viewer", "api-key", "key:"+viewerID)
	if actor := asMap(t, hello["actor"], "hello.actor"); actor["name"] != "key:"+viewerID {
		t.Errorf("viewer hello actor = %v", actor)
	}
	// The channel is usable as a viewer.
	cViewer.writeJSON(map[string]any{"type": "ping", "id": 1})
	if reply := cViewer.readJSON(); reply["type"] != "pong" || reply["id"] != float64(1) {
		t.Errorf("viewer ping reply = %v", reply)
	}

	// The same API key is accepted as a Bearer token for rmk_ keys.
	cBearer, code, _ := wsDial(t, env.ts.URL, map[string]string{"Authorization": "Bearer " + viewerKey}, nil)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("viewer bearer handshake: status = %d, want 101", code)
	}
	expectHello(t, cBearer, "viewer", "api-key", "key:"+viewerID)

	// Revoking the key closes the door for new connections immediately.
	expectCode(t, env.master(http.MethodDelete, "/api/platform/api-keys/"+viewerID, ""), http.StatusOK)
	if _, code, _ := wsDial(t, env.ts.URL, map[string]string{"X-API-Key": viewerKey}, nil); code != http.StatusUnauthorized {
		t.Errorf("revoked key handshake: status = %d, want 401", code)
	}
	if _, code, _ := wsDial(t, env.ts.URL, map[string]string{"Authorization": "Bearer " + viewerKey}, nil); code != http.StatusUnauthorized {
		t.Errorf("revoked bearer handshake: status = %d, want 401", code)
	}
}

func TestWSCommands(t *testing.T) {
	env := newPlatformEnv(t, nil)
	env.state.Set("router.test.a", 1, "test")
	env.state.Set("router.test.b", "two", "test")
	env.state.Set("other.value", true, "test")

	c := connectWSMaster(t, env)

	// ping with a string id.
	c.writeJSON(map[string]any{"type": "ping", "id": "p1"})
	reply := c.readJSON()
	if reply["type"] != "pong" || reply["id"] != "p1" {
		t.Fatalf("ping reply = %v", reply)
	}
	if _, ok := reply["ts"].(float64); !ok {
		t.Errorf("pong ts = %v (%T), want number", reply["ts"], reply["ts"])
	}

	// "command" alias, numeric id and case-insensitive command name.
	c.writeJSON(map[string]any{"command": "PING", "id": 7})
	reply = c.readJSON()
	if reply["type"] != "pong" || reply["id"] != float64(7) {
		t.Fatalf("ping via command alias = %v", reply)
	}
	if _, present := reply["error"]; present {
		t.Errorf("successful pong carries error: %v", reply)
	}

	// Pings without an id do not echo one.
	c.writeJSON(map[string]any{"type": "ping"})
	reply = c.readJSON()
	if reply["type"] != "pong" {
		t.Fatalf("default ping = %v", reply)
	}
	if _, present := reply["id"]; present {
		t.Errorf("pong without request id echoed an id: %v", reply)
	}

	// state for a single existing topic.
	c.writeJSON(map[string]any{"type": "state", "topic": "router.test.a", "id": "s1"})
	reply = c.readJSON()
	if reply["type"] != "state" || reply["id"] != "s1" || reply["topic"] != "router.test.a" || reply["exists"] != true {
		t.Fatalf("state(topic) reply = %v", reply)
	}
	entry := asMap(t, reply["entry"], "entry")
	if entry["value"] != float64(1) || entry["source"] != "test" {
		t.Errorf("state(topic) entry = %v", entry)
	}
	if _, ok := entry["ts"].(float64); !ok {
		t.Errorf("entry ts = %v (%T), want number", entry["ts"], entry["ts"])
	}

	// "cmd" alias for a missing topic: exists=false and no entry.
	c.writeJSON(map[string]any{"cmd": "state", "topic": "router.test.missing"})
	reply = c.readJSON()
	if reply["type"] != "state" || reply["exists"] != false || reply["topic"] != "router.test.missing" {
		t.Fatalf("state(missing topic) reply = %v", reply)
	}
	if _, present := reply["entry"]; present {
		t.Errorf("missing topic returned an entry: %v", reply)
	}
	if _, present := reply["id"]; present {
		t.Errorf("reply without request id echoed an id: %v", reply)
	}

	// Snapshot of all topics (default limit covers 3 topics).
	c.writeJSON(map[string]any{"type": "state"})
	reply = c.readJSON()
	if reply["type"] != "state" || reply["total"] != float64(3) || reply["truncated"] != false {
		t.Fatalf("state snapshot = %v", reply)
	}
	entries := asMap(t, reply["entries"], "entries")
	if len(entries) != 3 {
		t.Fatalf("snapshot returned %d entries, want 3: %v", len(entries), entries)
	}
	if got := asMap(t, entries["router.test.a"], "entries[router.test.a]"); got["value"] != float64(1) || got["source"] != "test" {
		t.Errorf("snapshot entry router.test.a = %v", got)
	}
	if got := asMap(t, entries["router.test.b"], "entries[router.test.b]"); got["value"] != "two" {
		t.Errorf("snapshot entry router.test.b = %v", got)
	}

	// Limit truncates the snapshot and reports it.
	c.writeJSON(map[string]any{"type": "state", "limit": 2})
	reply = c.readJSON()
	if reply["total"] != float64(3) || reply["truncated"] != true {
		t.Fatalf("limited snapshot = %v", reply)
	}
	entries = asMap(t, reply["entries"], "entries")
	if len(entries) != 2 {
		t.Fatalf("limit=2 returned %d entries: %v", len(entries), entries)
	}
	// Sorted topic order means the first two topics are chosen.
	if _, ok := entries["other.value"]; !ok {
		t.Errorf("limited snapshot lacks other.value: %v", entries)
	}
	if _, ok := entries["router.test.a"]; !ok {
		t.Errorf("limited snapshot lacks router.test.a: %v", entries)
	}
	if _, ok := entries["router.test.b"]; ok {
		t.Errorf("limited snapshot was not taken in sorted order: %v", entries)
	}
	// Limits above the server maximum are clamped, not rejected.
	c.writeJSON(map[string]any{"type": "state", "limit": 5000})
	reply = c.readJSON()
	if reply["total"] != float64(3) || len(asMap(t, reply["entries"], "entries")) != 3 {
		t.Errorf("large-limit snapshot = %v", reply)
	}
	// Negative limit falls back to the default.
	c.writeJSON(map[string]any{"type": "state", "limit": -5})
	reply = c.readJSON()
	if reply["total"] != float64(3) || len(asMap(t, reply["entries"], "entries")) != 3 {
		t.Errorf("negative-limit snapshot = %v", reply)
	}

	// Topic wildcard query.
	c.writeJSON(map[string]any{"type": "topics", "pattern": "router.test.*", "id": "t1"})
	reply = c.readJSON()
	if reply["type"] != "topics" || reply["id"] != "t1" || reply["pattern"] != "router.test.*" {
		t.Fatalf("topics reply = %v", reply)
	}
	if got := stringSlice(t, reply["topics"], "topics"); strings.Join(got, ",") != "router.test.a,router.test.b" {
		t.Errorf("topics(router.test.*) = %v", got)
	}
	// Multi-level wildcard and an exact topic (no wildcard).
	c.writeJSON(map[string]any{"type": "topics", "pattern": "**"})
	reply = c.readJSON()
	if got := stringSlice(t, reply["topics"], "topics"); strings.Join(got, ",") != "other.value,router.test.a,router.test.b" {
		t.Errorf("topics(**) = %v", got)
	}
	c.writeJSON(map[string]any{"type": "topics", "pattern": "other.value"})
	reply = c.readJSON()
	if got := stringSlice(t, reply["topics"], "topics"); strings.Join(got, ",") != "other.value" {
		t.Errorf("topics(other.value) = %v", got)
	}
	// A pattern matching nothing yields an empty array, not null.
	c.writeJSON(map[string]any{"type": "topics", "pattern": "nothing.*"})
	reply = c.readJSON()
	if got := stringSlice(t, reply["topics"], "topics"); len(got) != 0 {
		t.Errorf("topics(nothing.*) = %v, want empty", got)
	}

	// Type and pattern are trimmed before matching.
	c.writeJSON(map[string]any{"type": " Topics ", "pattern": "  other.value  "})
	reply = c.readJSON()
	if reply["type"] != "topics" || reply["pattern"] != "other.value" {
		t.Errorf("trimmed topics command = %v", reply)
	}

	// Malformed JSON gets a protocol-level error reply and the connection stays usable.
	c.mustWriteFrame(true, wsOpText, []byte("{not json"), true)
	reply = c.readJSON()
	if reply["type"] != "error" {
		t.Fatalf("invalid JSON reply = %v, want error", reply)
	}
	if msg, _ := reply["error"].(string); !strings.Contains(msg, "invalid JSON") {
		t.Errorf("invalid JSON error = %q", msg)
	}

	// Unknown command.
	c.writeJSON(map[string]any{"type": "bogus"})
	reply = c.readJSON()
	if reply["type"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "unknown command: bogus") {
		t.Fatalf("unknown command reply = %v", reply)
	}
	// Empty command object.
	c.writeJSON(map[string]any{})
	reply = c.readJSON()
	if reply["type"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "unknown command") {
		t.Fatalf("empty command reply = %v", reply)
	}

	// The connection is still healthy after all the error replies.
	c.writeJSON(map[string]any{"type": "ping", "id": "last"})
	if reply := c.readJSON(); reply["type"] != "pong" || reply["id"] != "last" {
		t.Fatalf("ping after errors = %v", reply)
	}
}

func TestWSProtocolViolations(t *testing.T) {
	env := newPlatformEnv(t, nil)

	cases := []struct {
		name     string
		send     func(t *testing.T, c *wsTestConn)
		wantCode uint16
	}{
		{
			name: "unmasked client frame",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(true, wsOpText, []byte(`{"type":"ping"}`), false)
			},
			wantCode: 1002,
		},
		{
			name: "reserved bits set",
			send: func(t *testing.T, c *wsTestConn) {
				// FIN + RSV1 + text, masked bit with zero length.
				c.mustWriteRaw([]byte{0xC1, 0x80})
			},
			wantCode: 1002,
		},
		{
			name: "binary frame",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(true, wsOpBinary, []byte{1, 2, 3}, true)
			},
			wantCode: 1003,
		},
		{
			name: "fragmented control frame",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(false, wsOpPing, []byte("x"), true)
			},
			wantCode: 1002,
		},
		{
			name: "oversized control frame",
			send: func(t *testing.T, c *wsTestConn) {
				// Masked ping announcing 126 bytes (control frames are capped at 125).
				c.mustWriteRaw([]byte{0x89, 0xFE, 0x00, 0x7E})
			},
			wantCode: 1002,
		},
		{
			name: "unknown opcode",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(true, 0x3, []byte("x"), true)
			},
			wantCode: 1002,
		},
		{
			name: "continuation without a message",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(true, wsOpContinuation, []byte("x"), true)
			},
			wantCode: 1002,
		},
		{
			name: "new text frame inside a fragmented message",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(false, wsOpText, []byte("{"), true)
				c.mustWriteFrame(true, wsOpText, []byte("}"), true)
			},
			wantCode: 1002,
		},
		{
			name: "frame larger than the message limit",
			send: func(t *testing.T, c *wsTestConn) {
				// FIN + text, masked, 64-bit length wsMaxMessage+1. The server
				// rejects the frame from its header, so no payload is needed.
				c.mustWriteRaw([]byte{0x81, 0xFF, 0, 0, 0, 0, 0, 0x10, 0x00, 0x01})
			},
			wantCode: 1009,
		},
		{
			name: "fragmented message exceeding the assembled limit",
			send: func(t *testing.T, c *wsTestConn) {
				c.mustWriteFrame(false, wsOpText, []byte(`{"type":"ping"`), true)
				// A single continuation fragment at the per-frame limit pushes
				// the assembled message over the 1 MiB cap.
				c.mustWriteFrame(true, wsOpContinuation, bytes.Repeat([]byte("a"), wsMaxMessage), true)
			},
			wantCode: 1009,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := connectWSMaster(t, env)
			tc.send(t, c)
			code, reason := c.readClose()
			if code != tc.wantCode {
				t.Fatalf("close code = %d (reason %q), want %d", code, reason, tc.wantCode)
			}
			// The server must close the TCP connection after a protocol error.
			c.assertClosed()
		})
	}
}

// assertClosed checks that the server closes the TCP connection promptly.
func (c *wsTestConn) assertClosed() {
	c.t.Helper()
	if _, err := c.readFrame(wsTestTimeout); err == nil {
		c.t.Fatalf("server kept the connection open after a close frame")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		c.t.Fatalf("server did not close the TCP connection: %v", err)
	}
}

func TestWSFramingAndControlFrames(t *testing.T) {
	env := newPlatformEnv(t, nil)
	c := connectWSMaster(t, env)

	// A masked client ping is answered with a pong carrying the same payload.
	c.mustWriteFrame(true, wsOpPing, []byte("hello-ping"), true)
	f, err := c.readFrame(wsTestTimeout)
	if err != nil {
		t.Fatalf("read pong: %v", err)
	}
	if f.opcode != wsOpPong || !f.fin || string(f.payload) != "hello-ping" {
		t.Fatalf("ping reply = opcode %d fin %v payload %q, want pong %q", f.opcode, f.fin, f.payload, "hello-ping")
	}

	// An empty ping gets an empty pong.
	c.mustWriteFrame(true, wsOpPing, nil, true)
	f, err = c.readFrame(wsTestTimeout)
	if err != nil {
		t.Fatalf("read empty pong: %v", err)
	}
	if f.opcode != wsOpPong || len(f.payload) != 0 {
		t.Fatalf("empty ping reply = opcode %d payload %q", f.opcode, f.payload)
	}

	// An unsolicited pong from the client is ignored (RFC 6455 section 5.5.3).
	c.mustWriteFrame(true, wsOpPong, []byte("unsolicited"), true)

	// Fragmented text message with an interleaved control ping: the ping is
	// answered immediately (before the message completes) and the assembled
	// message is processed once the final continuation arrives.
	c.mustWriteFrame(false, wsOpText, []byte(`{"type":"pi`), true)
	c.mustWriteFrame(true, wsOpPing, []byte("mid"), true)
	c.mustWriteFrame(true, wsOpContinuation, []byte(`ng","id":"frag"}`), true)
	f, err = c.readFrame(wsTestTimeout)
	if err != nil {
		t.Fatalf("read interleaved pong: %v", err)
	}
	if f.opcode != wsOpPong || string(f.payload) != "mid" {
		t.Fatalf("interleaved control reply = opcode %d payload %q, want pong %q", f.opcode, f.payload, "mid")
	}
	reply := c.readJSON()
	if reply["type"] != "pong" || reply["id"] != "frag" {
		t.Fatalf("reply to fragmented ping = %v", reply)
	}

	// A message split into more than two fragments works as well, including
	// an empty continuation fragment.
	c.mustWriteFrame(false, wsOpText, []byte(`{"type":`), true)
	c.mustWriteFrame(false, wsOpContinuation, []byte(`"st`), true)
	c.mustWriteFrame(false, wsOpContinuation, nil, true)
	c.mustWriteFrame(true, wsOpContinuation, []byte(`ate","limit":1}`), true)
	reply = c.readJSON()
	if reply["type"] != "state" || reply["total"] == nil {
		t.Fatalf("reply to multi-fragment message = %v", reply)
	}

	// UTF-8 text split across fragments must be reassembled at the byte
	// level without corrupting multi-byte runes.
	msg := []byte(`{"type":"ping","id":"привет"}`)
	split := bytes.Index(msg, []byte("привет")) + 2 // inside the first Cyrillic rune
	c.mustWriteFrame(false, wsOpText, msg[:split], true)
	c.mustWriteFrame(true, wsOpContinuation, msg[split:], true)
	reply = c.readJSON()
	if reply["type"] != "pong" || reply["id"] != "привет" {
		t.Fatalf("reply to split UTF-8 message = %v", reply)
	}

	// Close handshake: the server echoes the close code and then hangs up.
	c.mustWriteFrame(true, wsOpClose, []byte{0x03, 0xE8, 'b', 'y', 'e'}, true) // 1000, "bye"
	code, _ := c.readClose()
	if code != 1000 {
		t.Fatalf("close echo code = %d, want 1000", code)
	}
	c.assertClosed()
}

func TestWSHubEventsAndStatePump(t *testing.T) {
	env := newPlatformEnv(t, nil)
	c := connectWSMaster(t, env)

	// Direct hub events are forwarded as {"type":<kind>,"data":...,"ts":...}.
	env.srv.hub.Publish("automation", map[string]any{"automationId": "auto1", "ok": true, "id": "run_1"})
	msg := c.readJSON()
	if msg["type"] != "automation" {
		t.Fatalf("event type = %v, want automation (%v)", msg["type"], msg)
	}
	data := asMap(t, msg["data"], "automation event data")
	if data["automationId"] != "auto1" || data["ok"] != true || data["id"] != "run_1" {
		t.Errorf("automation event data = %v", data)
	}
	if _, ok := msg["ts"].(float64); !ok {
		t.Errorf("event ts = %v (%T), want number", msg["ts"], msg["ts"])
	}

	// A second event kind arrives on the same connection in order.
	env.srv.hub.Publish("plugin", map[string]any{"pluginId": "echo", "ok": false})
	msg = c.readJSON()
	if msg["type"] != "plugin" || asMap(t, msg["data"], "plugin event data")["pluginId"] != "echo" {
		t.Fatalf("plugin event = %v", msg)
	}

	// With the real event pumps running, state changes reach the channel as
	// "state" events whose data is the state.Change document.
	env.srv.startEventPumps()
	env.state.Set("router.ext.ws.probe", 42, "test")
	msg = c.readJSON()
	if msg["type"] != "state" {
		t.Fatalf("state pump event type = %v, want state (%v)", msg["type"], msg)
	}
	change := asMap(t, msg["data"], "state event data")
	if change["topic"] != "router.ext.ws.probe" || change["value"] != float64(42) || change["source"] != "test" {
		t.Errorf("state event data = %v", change)
	}
	if _, ok := change["ts"].(float64); !ok {
		t.Errorf("state change ts = %v (%T), want number", change["ts"], change["ts"])
	}

	// Purely numeric hub event kinds are still delivered as events, and the
	// connection handles commands after events.
	env.srv.hub.Publish("backup", map[string]any{"action": "created", "name": "b.tar.gz"})
	msg = c.readJSON()
	if msg["type"] != "backup" || asMap(t, msg["data"], "backup event data")["name"] != "b.tar.gz" {
		t.Fatalf("backup event = %v", msg)
	}
	c.writeJSON(map[string]any{"type": "ping", "id": "after-events"})
	if reply := c.readJSON(); reply["type"] != "pong" || reply["id"] != "after-events" {
		t.Fatalf("ping after events = %v", reply)
	}
}

func TestWSMultipleClientsAreIndependent(t *testing.T) {
	env := newPlatformEnv(t, nil)
	a, code, _ := wsDial(t, env.ts.URL, wsAuthHeader(), nil)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("client A handshake = %d", code)
	}
	expectHello(t, a, "admin", "token", "token")
	b, code, _ := wsDial(t, env.ts.URL, wsAuthHeader(), nil)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("client B handshake = %d", code)
	}
	expectHello(t, b, "admin", "token", "token")

	// Both clients receive the broadcast event.
	env.srv.hub.Publish("platform", map[string]any{"kind": "room", "detail": "created"})
	for name, c := range map[string]*wsTestConn{"A": a, "B": b} {
		msg := c.readJSON()
		if msg["type"] != "platform" {
			t.Fatalf("client %s event = %v", name, msg)
		}
	}

	// A protocol violation on one connection closes only that connection.
	a.mustWriteFrame(true, wsOpBinary, []byte{9}, true)
	if code, _ := a.readClose(); code != 1003 {
		t.Fatalf("client A close code = %d, want 1003", code)
	}
	a.assertClosed()

	// Client B keeps working and still receives events.
	b.writeJSON(map[string]any{"type": "ping", "id": "b-ok"})
	if reply := b.readJSON(); reply["type"] != "pong" || reply["id"] != "b-ok" {
		t.Fatalf("client B ping = %v", reply)
	}
	env.srv.hub.Publish("platform", map[string]any{"kind": "room", "detail": "deleted"})
	if msg := b.readJSON(); msg["type"] != "platform" {
		t.Fatalf("client B event after A closed = %v", msg)
	}
}
