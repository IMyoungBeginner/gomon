// WebSocket 实时推送：手写 RFC 6455 握手与帧编解码（只用标准库），
// 按订阅的频道推送 stat / procs / services / alerts / probes / logs / docker / net 数据。
//
// 服务端以采集器的广播通道（updateSource）为触发源，只读取原子快照，不参与采集。
package server

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomon/internal/model"
)

const (
	wsOpText  = 0x1
	wsOpClose = 0x8
	wsOpPing  = 0x9
	wsOpPong  = 0xa

	wsMaxMessage = 16 << 10
)

// updateSource 由采集器实现，用关闭并替换通道的方式广播采样事件。
type updateSource interface {
	StatUpdates() <-chan struct{}
	ProcUpdates() <-chan struct{}
	ServiceUpdates() <-chan struct{}
	AlertUpdates() <-chan struct{}
}

type wsConn struct {
	conn    net.Conn
	rw      *bufio.ReadWriter
	writeMu sync.Mutex
}

type wsCommand struct {
	Type   string `json:"type"`
	Sort   string `json:"sort"`
	Limit  int    `json:"limit"`
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
}

type wsSession struct {
	server   *Server
	conn     *wsConn
	ctx      context.Context
	channels map[string]bool
	sortBy   string
	limit    int
}

// handleWebSocket 升级为 WebSocket，并按查询参数订阅 stat/procs/docker。
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !headerToken(r.Header, "Upgrade", "websocket") || !headerToken(r.Header, "Connection", "upgrade") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" || !wsOriginOK(r) {
		http.Error(w, "invalid websocket request", http.StatusBadRequest)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		http.Error(w, "invalid websocket key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket unsupported", http.StatusNotImplemented)
		return
	}

	netConn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	conn := &wsConn{conn: netConn, rw: rw}
	defer netConn.Close()
	_ = netConn.SetDeadline(time.Time{})

	accept := wsAccept(key)
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
	if err := rw.Flush(); err != nil {
		return
	}

	sess := &wsSession{server: s, conn: conn, ctx: r.Context(), channels: map[string]bool{}, sortBy: "cpu", limit: 50}
	for _, name := range strings.Split(r.URL.Query().Get("channels"), ",") {
		switch strings.TrimSpace(name) {
		case "stat", "procs", "docker", "net", "services", "alerts", "probes", "logs":
			sess.channels[strings.TrimSpace(name)] = true
		}
	}
	if len(sess.channels) == 0 {
		sess.channels["stat"] = true
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			sess.limit = n
		}
	}
	sess.limit = clampWS(sess.limit, 1, 100)
	if sortBy := r.URL.Query().Get("sort"); validProcSort(sortBy) {
		sess.sortBy = sortBy
	}

	if err := sess.sendAll(); err != nil {
		return
	}
	sess.loop()
}

func (s *wsSession) loop() {
	commands := make(chan wsCommand, 8)
	readDone := make(chan struct{})
	done := make(chan struct{})
	defer close(done)
	go s.conn.readLoop(commands, readDone, done)

	var statEvents, procEvents, serviceEvents, alertEvents <-chan struct{}
	if src, ok := s.server.src.(updateSource); ok {
		if s.channels["stat"] {
			statEvents = src.StatUpdates()
		}
		if s.channels["procs"] {
			procEvents = src.ProcUpdates()
		}
		if s.channels["services"] {
			serviceEvents = src.ServiceUpdates()
		}
		if s.channels["alerts"] {
			alertEvents = src.AlertUpdates()
		}
	}

	var statTicker, procTicker, dockerTicker, netTicker, serviceTicker, alertTicker, probeTicker *time.Ticker
	var statTick, procTick, dockerTick, netTick, serviceTick, alertTick, probeTick <-chan time.Time
	if s.channels["stat"] && statEvents == nil {
		statTicker = time.NewTicker(time.Duration(s.server.cfg.Interval) * time.Second)
		statTick = statTicker.C
		defer statTicker.Stop()
	}
	if s.channels["procs"] && procEvents == nil {
		procTicker = time.NewTicker(time.Duration(s.server.cfg.ProcInterval) * time.Second)
		procTick = procTicker.C
		defer procTicker.Stop()
	}
	if s.channels["docker"] {
		dockerTicker = time.NewTicker(2 * time.Second)
		dockerTick = dockerTicker.C
		defer dockerTicker.Stop()
	}
	if s.channels["net"] {
		netTicker = time.NewTicker(time.Duration(s.server.cfg.Interval) * time.Second)
		netTick = netTicker.C
		defer netTicker.Stop()
	}
	if s.channels["services"] && serviceEvents == nil {
		serviceTicker = time.NewTicker(15 * time.Second)
		serviceTick = serviceTicker.C
		defer serviceTicker.Stop()
	}
	if s.channels["alerts"] && alertEvents == nil {
		alertTicker = time.NewTicker(time.Duration(s.server.cfg.Interval) * time.Second)
		alertTick = alertTicker.C
		defer alertTicker.Stop()
	}
	if s.channels["probes"] {
		probeTicker = time.NewTicker(10 * time.Second)
		probeTick = probeTicker.C
		defer probeTicker.Stop()
	}
	pingTicker := time.NewTicker(30 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-readDone:
			return
		case <-pingTicker.C:
			if err := s.conn.writeFrame(wsOpPing, nil); err != nil {
				return
			}
		case <-statTick:
			if err := s.sendStat(); err != nil {
				return
			}
		case <-procTick:
			if err := s.sendProcs(); err != nil {
				return
			}
		case <-dockerTick:
			if err := s.sendDocker(); err != nil {
				return
			}
		case <-netTick:
			if err := s.sendNet(); err != nil {
				return
			}
		case <-serviceTick:
			if err := s.sendServices(); err != nil {
				return
			}
		case <-alertTick:
			if err := s.sendAlerts(); err != nil {
				return
			}
		case <-probeTick:
			if err := s.sendProbes(); err != nil {
				return
			}
		case <-statEvents:
			if err := s.sendStat(); err != nil {
				return
			}
			statEvents = s.server.src.(updateSource).StatUpdates()
		case <-procEvents:
			if err := s.sendProcs(); err != nil {
				return
			}
			procEvents = s.server.src.(updateSource).ProcUpdates()
		case <-serviceEvents:
			if err := s.sendServices(); err != nil {
				return
			}
			serviceEvents = s.server.src.(updateSource).ServiceUpdates()
		case <-alertEvents:
			if err := s.sendAlerts(); err != nil {
				return
			}
			alertEvents = s.server.src.(updateSource).AlertUpdates()
		case cmd := <-commands:
			switch cmd.Type {
			case "refresh":
				if err := s.sendAll(); err != nil {
					return
				}
			case "procs":
				if validProcSort(cmd.Sort) {
					s.sortBy = cmd.Sort
				}
				if cmd.Limit > 0 {
					s.limit = clampWS(cmd.Limit, 1, 100)
				}
				if s.channels["procs"] {
					if err := s.sendProcs(); err != nil {
						return
					}
				}
			case "logs":
				if s.channels["logs"] {
					if err := s.sendLogs(cmd.Name, cmd.Offset); err != nil {
						return
					}
				}
			}
		}
	}
}

func (s *wsSession) sendAll() error {
	if s.channels["stat"] {
		if err := s.sendStat(); err != nil {
			return err
		}
	}
	if s.channels["procs"] {
		if err := s.sendProcs(); err != nil {
			return err
		}
	}
	if s.channels["docker"] {
		if err := s.sendDocker(); err != nil {
			return err
		}
	}
	if s.channels["net"] {
		if err := s.sendNet(); err != nil {
			return err
		}
	}
	if s.channels["services"] {
		if err := s.sendServices(); err != nil {
			return err
		}
	}
	if s.channels["alerts"] {
		if err := s.sendAlerts(); err != nil {
			return err
		}
	}
	if s.channels["probes"] {
		if err := s.sendProbes(); err != nil {
			return err
		}
	}
	return nil
}

func (s *wsSession) sendNet() error {
	return s.sendJSON("net", s.server.src.Net())
}

func (s *wsSession) sendServices() error {
	return s.sendJSON("services", s.server.src.Services())
}

func (s *wsSession) sendAlerts() error {
	return s.sendJSON("alerts", s.server.src.Alerts())
}

func (s *wsSession) sendProbes() error {
	return s.sendJSON("probes", s.server.src.Probes())
}

// sendLogs 按客户端提供的文件与偏移返回增量内容，文件必须在配置白名单内。
func (s *wsSession) sendLogs(name string, offset int64) error {
	f, ok := s.server.logFileByName(name)
	if !ok {
		return s.sendJSON("logs_error", map[string]string{"error": "未知的日志文件"})
	}
	chunk, err := readLogChunk(f.Path, offset)
	if err != nil {
		return s.sendJSON("logs_error", map[string]string{"error": err.Error()})
	}
	chunk.Name = f.Name
	return s.sendJSON("logs", chunk)
}

func (s *wsSession) sendStat() error {
	snap := s.server.src.Snapshot()
	if snap.Ts == 0 {
		return nil
	}
	return s.sendJSON("stat", snap)
}

func (s *wsSession) sendProcs() error {
	return s.sendJSON("procs", model.ProcList{Ts: time.Now().Unix(), Items: s.server.src.Procs(s.sortBy, s.limit)})
}

func (s *wsSession) sendDocker() error {
	if s.server.docker == nil {
		return s.sendJSON("docker_error", map[string]string{"error": "Docker 功能未启用"})
	}
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	items, err := s.server.docker.List(ctx)
	if err != nil {
		return s.sendJSON("docker_error", map[string]string{"error": err.Error()})
	}
	return s.sendJSON("docker", map[string]any{"ts": time.Now().Unix(), "count": len(items), "items": items})
}

func (s *wsSession) sendJSON(kind string, data any) error {
	payload, err := json.Marshal(map[string]any{"type": kind, "data": data})
	if err != nil {
		return err
	}
	return s.conn.writeFrame(wsOpText, payload)
}

// readLoop 处理客户端命令与控制帧；写操作统一通过写锁避免帧交叉。
func (c *wsConn) readLoop(commands chan<- wsCommand, readDone, done chan struct{}) {
	defer close(readDone)
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(75 * time.Second))
		op, payload, err := c.readFrame()
		if err != nil {
			return
		}
		switch op {
		case wsOpClose:
			_ = c.writeFrame(wsOpClose, nil)
			return
		case wsOpPing:
			if err := c.writeFrame(wsOpPong, payload); err != nil {
				return
			}
		case wsOpPong:
			continue
		case wsOpText:
			var cmd wsCommand
			if json.Unmarshal(payload, &cmd) != nil {
				continue
			}
			select {
			case commands <- cmd:
			case <-done:
				return
			}
		}
	}
}

// readFrame 读取一个客户端帧，强制掩码并限制消息体积。
func (c *wsConn) readFrame() (byte, []byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(c.rw, head[:]); err != nil {
		return 0, nil, err
	}
	if head[0]&0x70 != 0 || head[0]&0x80 == 0 || head[1]&0x80 == 0 {
		return 0, nil, fmt.Errorf("invalid websocket frame")
	}
	op := head[0] & 0x0f
	n := uint64(head[1] & 0x7f)
	if n == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if n == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	if n > wsMaxMessage || (op >= wsOpClose && n > 125) {
		return 0, nil, fmt.Errorf("websocket message too large")
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.rw, mask[:]); err != nil {
		return 0, nil, err
	}
	payload := make([]byte, int(n))
	if _, err := io.ReadFull(c.rw, payload); err != nil {
		return 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return op, payload, nil
}

// writeFrame 写入服务端未掩码帧，同一连接的所有写操作串行执行。
func (c *wsConn) writeFrame(op byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))

	head := []byte{0x80 | op}
	n := len(payload)
	switch {
	case n < 126:
		head = append(head, byte(n))
	case n <= 65535:
		head = append(head, 126, byte(n>>8), byte(n))
	default:
		head = append(head, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		head = append(head, ext[:]...)
	}
	if _, err := c.rw.Write(head); err != nil {
		return err
	}
	if _, err := c.rw.Write(payload); err != nil {
		return err
	}
	return c.rw.Flush()
}

func wsAccept(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func wsOriginOK(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

func headerToken(h http.Header, name, want string) bool {
	for _, part := range strings.Split(h.Get(name), ",") {
		if strings.EqualFold(strings.TrimSpace(part), want) {
			return true
		}
	}
	return false
}

func validProcSort(s string) bool {
	switch s {
	case "cpu", "mem", "pid", "name":
		return true
	}
	return false
}

func clampWS(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
