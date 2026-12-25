package control

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsGUID             = "258EAFA5-E914-47DA-958C-85AB70A47371"
	wsWriteTimeout     = 10 * time.Second
	wsCloseTimeout     = 1 * time.Second
	maxWSClientPayload = 65536
	maxWSControlLen    = 125

	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA

	wsCloseNormal       uint16 = 1000
	wsCloseGoingAway    uint16 = 1001
	wsCloseProtocolErr  uint16 = 1002
	wsCloseMessageToBig uint16 = 1009
)

type wsConn struct {
	conn    net.Conn
	rw      *bufio.ReadWriter
	writeMu sync.Mutex
	closed  bool
	cancel  context.CancelFunc
}

func (wc *wsConn) writeFrame(opcode byte, payload []byte) error {
	wc.writeMu.Lock()
	defer wc.writeMu.Unlock()
	if wc.closed {
		return net.ErrClosed
	}
	if err := wc.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); err != nil {
		return err
	}
	return writeUnmaskedWSFrame(wc.rw.Writer, opcode, payload)
}

func (wc *wsConn) sendClose(code uint16, reason string) {
	wc.writeMu.Lock()
	alreadyClosed := wc.closed
	wc.closed = true
	if !alreadyClosed {
		if len(reason) > maxWSControlLen-2 {
			reason = reason[:maxWSControlLen-2]
		}
		payload := make([]byte, 2+len(reason))
		binary.BigEndian.PutUint16(payload[:2], code)
		copy(payload[2:], reason)
		_ = wc.conn.SetWriteDeadline(time.Now().Add(wsCloseTimeout))
		_ = writeUnmaskedWSFrame(wc.rw.Writer, wsOpClose, payload)
		_ = wc.conn.Close()
	}
	wc.writeMu.Unlock()
	if wc.cancel != nil {
		wc.cancel()
	}
}

func writeUnmaskedWSFrame(w *bufio.Writer, opcode byte, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	var hdrLen int
	switch {
	case n < 126:
		hdr[1] = byte(n)
		hdrLen = 2
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := w.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return w.Flush()
}

type wsFrameErr struct {
	code uint16
	msg  string
}

func (e wsFrameErr) Error() string { return e.msg }

func readClientWSFrame(br *bufio.Reader) (opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, nil, err
	}
	fin := hdr[0]&0x80 != 0
	rsv := hdr[0] & 0x70
	opcode = hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7f)

	if rsv != 0 {
		return 0, nil, wsFrameErr{code: wsCloseProtocolErr, msg: "reserved bits must be 0"}
	}
	if !masked {
		return 0, nil, wsFrameErr{code: wsCloseProtocolErr, msg: "client frame must be masked"}
	}
	switch opcode {
	case wsOpContinuation, wsOpText, wsOpBinary, wsOpClose, wsOpPing, wsOpPong:
	default:
		return 0, nil, wsFrameErr{code: wsCloseProtocolErr, msg: "invalid websocket opcode"}
	}

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
		if length>>63 != 0 {
			return 0, nil, wsFrameErr{code: wsCloseProtocolErr, msg: "invalid 64-bit length"}
		}
	}

	if opcode&0x08 != 0 {
		if !fin {
			return 0, nil, wsFrameErr{code: wsCloseProtocolErr, msg: "fragmented control frame"}
		}
		if length > maxWSControlLen {
			return 0, nil, wsFrameErr{code: wsCloseProtocolErr, msg: "control frame too large"}
		}
	}
	if length > maxWSClientPayload {
		return 0, nil, wsFrameErr{code: wsCloseMessageToBig, msg: "client frame exceeds 64 KiB"}
	}

	var mask [4]byte
	if _, err := io.ReadFull(br, mask[:]); err != nil {
		return 0, nil, err
	}
	if length > 0 {
		payload = make([]byte, length)
		if _, err := io.ReadFull(br, payload); err != nil {
			return 0, nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, hdrVal := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(hdrVal, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

func validateWSOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 || origins[0] == "" {
		return false
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Opaque != "" || u.User != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func validateWSKey(r *http.Request) (string, bool) {
	vals := r.Header.Values("Sec-WebSocket-Key")
	if len(vals) != 1 {
		return "", false
	}
	key := strings.TrimSpace(vals[0])
	if key == "" {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		return "", false
	}
	return key, true
}

func (s *Server) registerWS(wc *wsConn) {
	s.wsMu.Lock()
	if s.wsConns == nil {
		s.wsConns = make(map[*wsConn]struct{})
	}
	s.wsConns[wc] = struct{}{}
	s.wsMu.Unlock()
}

func (s *Server) unregisterWS(wc *wsConn) {
	s.wsMu.Lock()
	delete(s.wsConns, wc)
	s.wsMu.Unlock()
}

// CloseWebSockets sends Close 1001 to all active WebSocket event subscribers
// and closes their underlying connections so daemon shutdown finishes promptly.
func (s *Server) CloseWebSockets() {
	s.wsMu.Lock()
	conns := make([]*wsConn, 0, len(s.wsConns))
	for wc := range s.wsConns {
		conns = append(conns, wc)
	}
	s.wsConns = make(map[*wsConn]struct{})
	s.wsMu.Unlock()
	for _, wc := range conns {
		wc.sendClose(wsCloseGoingAway, "server shutting down")
	}
}

func (s *Server) handleEventsWS(w http.ResponseWriter, r *http.Request, afterSeq uint64, topics map[string]bool) {
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		writeError(w, http.StatusUpgradeRequired, "upgrade_required", "Sec-WebSocket-Version must be 13")
		return
	}
	wsKey, ok := validateWSKey(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_websocket_key", "Sec-WebSocket-Key must base64-decode to 16 bytes")
		return
	}
	if !validateWSOrigin(r) {
		writeError(w, http.StatusForbidden, "forbidden_origin", "cross-origin WebSocket upgrades are forbidden")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeError(w, http.StatusInternalServerError, "hijack_unsupported", "response writer does not support hijacking")
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "hijack_failed", err.Error())
		return
	}

	sum := sha1.Sum([]byte(wsKey + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	handshake := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if _, err := rw.Writer.WriteString(handshake); err != nil {
		_ = conn.Close()
		return
	}
	if err := rw.Writer.Flush(); err != nil {
		_ = conn.Close()
		return
	}

	connCtx, cancel := context.WithCancel(r.Context())
	wc := &wsConn{conn: conn, rw: rw, cancel: cancel}
	s.registerWS(wc)
	defer func() {
		s.unregisterWS(wc)
		wc.sendClose(wsCloseNormal, "")
	}()

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer cancel()
		for {
			op, payload, err := readClientWSFrame(rw.Reader)
			if err != nil {
				var fe wsFrameErr
				if errors.As(err, &fe) {
					wc.sendClose(fe.code, fe.msg)
				}
				return
			}
			switch op {
			case wsOpPing:
				if err := wc.writeFrame(wsOpPong, payload); err != nil {
					return
				}
			case wsOpClose:
				code := wsCloseNormal
				if len(payload) >= 2 {
					code = binary.BigEndian.Uint16(payload[:2])
				}
				wc.sendClose(code, "")
				return
			case wsOpPong, wsOpText, wsOpBinary, wsOpContinuation:
				// Drain bounded client frames safely; /v1/events is server-push.
			}
		}
	}()

	ch := s.cfg.Broker.Subscribe(connCtx, afterSeq, topics)
	for {
		select {
		case <-r.Context().Done():
			wc.sendClose(wsCloseGoingAway, "server shutting down")
			<-readerDone
			return
		case <-connCtx.Done():
			if r.Context().Err() != nil {
				wc.sendClose(wsCloseGoingAway, "server shutting down")
			} else {
				wc.sendClose(wsCloseNormal, "")
			}
			<-readerDone
			return
		case ev, open := <-ch:
			if !open {
				if r.Context().Err() != nil {
					wc.sendClose(wsCloseGoingAway, "server shutting down")
				} else {
					wc.sendClose(wsCloseNormal, "")
				}
				<-readerDone
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if err := wc.writeFrame(wsOpText, data); err != nil {
				wc.sendClose(wsCloseGoingAway, "write error")
				<-readerDone
				return
			}
		}
	}
}
