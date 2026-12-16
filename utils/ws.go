package utils

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type WSClient struct {
	conn      net.Conn
	mu        sync.Mutex
	done      chan struct{}
	closeOnce sync.Once
}

// Done is closed once the peer disconnects (or the connection is closed).
func (c *WSClient) Done() <-chan struct{} { return c.done }

func (c *WSClient) SendJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.writeFrame(0x1, payload)
}

func (c *WSClient) writeFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	header := make([]byte, 0, 10)
	header = append(header, 0x80|opcode)
	n := len(payload)
	switch {
	case n < 126:
		header = append(header, byte(n))
	case n <= 65535:
		header = append(header, 126)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		header = append(header, ext[:]...)
	default:
		header = append(header, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, ext[:]...)
	}
	if _, err := c.conn.Write(header); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (c *WSClient) Close() {
	c.closeOnce.Do(func() {
		_ = c.conn.Close()
		close(c.done)
	})
}

type WSHub struct {
	mu    sync.RWMutex
	rooms map[string]map[*WSClient]struct{}
}

func NewWSHub() *WSHub {
	return &WSHub{
		rooms: make(map[string]map[*WSClient]struct{}),
	}
}

func (h *WSHub) Add(room string, c *WSClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[room] == nil {
		h.rooms[room] = make(map[*WSClient]struct{})
	}
	h.rooms[room][c] = struct{}{}
	// Drop the client from the room as soon as it disconnects, instead of
	// waiting for the next failed write (which may never come).
	go func() {
		<-c.Done()
		h.Remove(room, c)
	}()
}

func (h *WSHub) Remove(room string, c *WSClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m := h.rooms[room]; m != nil {
		delete(m, c)
		if len(m) == 0 {
			delete(h.rooms, room)
		}
	}
	c.Close()
}

func (h *WSHub) Broadcast(room string, v any) {
	h.mu.RLock()
	clients := make([]*WSClient, 0, len(h.rooms[room]))
	for c := range h.rooms[room] {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	for _, c := range clients {
		if err := c.SendJSON(v); err != nil {
			h.Remove(room, c)
		}
	}
}

func UpgradeWebSocket(w http.ResponseWriter, r *http.Request) (*WSClient, error) {
	return UpgradeWebSocketWithProtocol(w, r, "")
}

// BearerTokenFromWSProtocol reads a token a browser sent as
// new WebSocket(url, ["bearer", token]). Browsers cannot set an Authorization
// header on WebSockets, and a token in the URL would end up in access logs.
func BearerTokenFromWSProtocol(r *http.Request) string {
	var parts []string
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(h, ",") {
			if t := strings.TrimSpace(p); t != "" {
				parts = append(parts, t)
			}
		}
	}
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "bearer") {
			return parts[i+1]
		}
	}
	return ""
}

// UpgradeWebSocketWithProtocol upgrades the connection and, when protocol is
// non-empty, confirms that subprotocol to the client.
func UpgradeWebSocketWithProtocol(w http.ResponseWriter, r *http.Request, protocol string) (*WSClient, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, http.ErrNotSupported
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return nil, http.ErrNotSupported
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return nil, err
	}

	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n"
	if protocol != "" {
		resp += "Sec-WebSocket-Protocol: " + protocol + "\r\n"
	}
	resp += "\r\n"
	if _, err := buf.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := buf.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}

	client := &WSClient{conn: conn, done: make(chan struct{})}
	// Drain client frames (ping/close) in background; a read error means the
	// peer is gone, so close the client and let the hub forget it.
	go func() {
		defer client.Close()
		tmp := make([]byte, 512)
		for {
			if _, err := conn.Read(tmp); err != nil {
				return
			}
		}
	}()
	// Send periodic WebSocket ping frames so reverse proxies (Nginx/Cloudflare)
	// do not drop idle connections after 60s.
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-client.Done():
				return
			case <-ticker.C:
				if err := client.writeFrame(0x9, nil); err != nil {
					client.Close()
					return
				}
			}
		}
	}()
	return client, nil
}
