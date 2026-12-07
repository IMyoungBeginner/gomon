// 连接状态采集：解析 /proc/net/{tcp,tcp6,udp,udp6}，统计监听端口与 TCP 状态分布，
// 并把套接字 inode 映射回进程（pid / 进程名 / 属主用户）。
//
// 扫描结果缓存 netCacheTTL（5 秒），进程归属缓存 procCacheTTL（30 秒），
// 避免高频遍历 /proc/<pid>/fd 带来的开销。
package collect

import (
	"bufio"
	"encoding/hex"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomon/internal/model"
)

const (
	netCacheTTL  = 5 * time.Second
	procCacheTTL = 30 * time.Second
	maxListeners = 500
)

var tcpStateNames = map[string]string{
	"01": "ESTABLISHED",
	"02": "SYN_SENT",
	"03": "SYN_RECV",
	"04": "FIN_WAIT1",
	"05": "FIN_WAIT2",
	"06": "TIME_WAIT",
	"07": "CLOSE",
	"08": "CLOSE_WAIT",
	"09": "LAST_ACK",
	"0A": "LISTEN",
	"0B": "CLOSING",
	"0C": "NEW_SYN_RECV",
}

// tcpStateOrder 控制前端展示顺序，关注度高的状态靠前。
var tcpStateOrder = []string{
	"ESTABLISHED", "LISTEN", "TIME_WAIT", "CLOSE_WAIT", "SYN_SENT",
	"SYN_RECV", "FIN_WAIT1", "FIN_WAIT2", "LAST_ACK", "CLOSING",
	"NEW_SYN_RECV", "CLOSE",
}

type procRef struct {
	pid     int
	name    string
	expires time.Time
}

// netScanner 解析 /proc/net 下的套接字表，并缓存 inode 到进程的映射。
type netScanner struct {
	mu      sync.Mutex
	info    model.NetInfo
	expires time.Time
	procs   map[uint64]procRef
	users   map[int]string
}

// Scan 返回监听端口与 TCP 状态统计，结果缓存 netCacheTTL。
func (n *netScanner) Scan() model.NetInfo {
	n.mu.Lock()
	defer n.mu.Unlock()

	now := time.Now()
	if !n.expires.IsZero() && now.Before(n.expires) {
		return n.info
	}

	states := map[string]int{}
	listeners := make([]model.Listener, 0, 32)
	need := map[uint64]bool{}

	for _, f := range []struct {
		path  string
		proto string
		v6    bool
		tcp   bool
	}{
		{"/proc/net/tcp", "tcp", false, true},
		{"/proc/net/tcp6", "tcp6", true, true},
		{"/proc/net/udp", "udp", false, false},
		{"/proc/net/udp6", "udp6", true, false},
	} {
		fh, err := os.Open(f.path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		first := true
		for sc.Scan() {
			if first {
				first = false
				continue
			}
			fields := strings.Fields(sc.Text())
			if len(fields) < 10 {
				continue
			}
			if f.tcp {
				state := tcpStateNames[fields[3]]
				if state == "" {
					state = "OTHER"
				}
				states[state]++
				if fields[3] != "0A" {
					continue
				}
			}

			ip, port, ok := parseProcAddr(fields[1], f.v6)
			if !ok || port == 0 {
				continue
			}
			if !f.tcp {
				// UDP 仅保留未连接（远端端口为 0）的绑定套接字
				if _, rport, ok := parseProcAddr(fields[2], f.v6); !ok || rport != 0 {
					continue
				}
			}

			ino, _ := strconv.ParseUint(fields[9], 10, 64)
			uid, _ := strconv.Atoi(fields[7])
			listeners = append(listeners, model.Listener{
				Proto:   f.proto,
				Addr:    ip.String(),
				Port:    port,
				Exposed: !ip.IsLoopback() && !ip.IsMulticast(),
				Inode:   ino,
				User:    n.userName(uid),
			})
			if ino > 0 {
				need[ino] = true
			}
		}
		_ = fh.Close()
	}

	n.resolveProcs(need, now)
	for i := range listeners {
		if ref, ok := n.procs[listeners[i].Inode]; ok && ref.pid > 0 {
			listeners[i].PID = ref.pid
			listeners[i].Process = ref.name
		}
	}
	if len(listeners) > maxListeners {
		listeners = listeners[:maxListeners]
	}
	sort.Slice(listeners, func(i, j int) bool {
		a, b := listeners[i], listeners[j]
		if a.Exposed != b.Exposed {
			return a.Exposed
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		if a.Proto != b.Proto {
			return a.Proto < b.Proto
		}
		return a.Addr < b.Addr
	})

	total := 0
	for _, c := range states {
		total += c
	}
	tcp := make([]model.ConnState, 0, len(tcpStateOrder)+1)
	for _, name := range tcpStateOrder {
		if c := states[name]; c > 0 {
			tcp = append(tcp, model.ConnState{Name: name, Count: c})
		}
	}
	if c := states["OTHER"]; c > 0 {
		tcp = append(tcp, model.ConnState{Name: "OTHER", Count: c})
	}

	n.info = model.NetInfo{Ts: now.Unix(), Listeners: listeners, TCP: tcp, Total: total}
	n.expires = now.Add(netCacheTTL)
	return n.info
}

// resolveProcs 扫描 /proc/<pid>/fd 将 socket inode 映射到进程；
// 找不到的 inode 做负缓存，避免每轮重复全盘扫描。
func (n *netScanner) resolveProcs(need map[uint64]bool, now time.Time) {
	if n.procs == nil {
		n.procs = make(map[uint64]procRef)
	}
	for ino, ref := range n.procs {
		if now.After(ref.expires) {
			delete(n.procs, ino)
		}
	}
	pending := 0
	for ino := range need {
		if _, ok := n.procs[ino]; !ok {
			pending++
		}
	}
	if pending == 0 {
		return
	}

	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, d := range dirs {
		if pending == 0 {
			break
		}
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		fdDir := "/proc/" + d.Name() + "/fd"
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(fdDir + "/" + fd.Name())
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			ino, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]"), 10, 64)
			if err != nil || !need[ino] {
				continue
			}
			if _, ok := n.procs[ino]; ok {
				continue
			}
			n.procs[ino] = procRef{pid: pid, name: readComm(pid), expires: now.Add(procCacheTTL)}
			pending--
		}
	}
	for ino := range need {
		if _, ok := n.procs[ino]; !ok {
			n.procs[ino] = procRef{expires: now.Add(procCacheTTL)}
		}
	}
}

func (n *netScanner) userName(uid int) string {
	if n.users == nil {
		n.users = map[int]string{0: "root"}
		if data, err := os.ReadFile("/etc/passwd"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				f := strings.Split(line, ":")
				if len(f) < 3 {
					continue
				}
				id, err := strconv.Atoi(f[2])
				if err != nil {
					continue
				}
				n.users[id] = f[0]
			}
		}
	}
	if name, ok := n.users[uid]; ok {
		return name
	}
	return strconv.Itoa(uid)
}

// parseProcAddr 解析 /proc/net 中的十六进制地址与端口。
// IPv4 为 4 字节整体倒序；IPv6 为 4 个 32 位字各自倒序。
func parseProcAddr(s string, v6 bool) (net.IP, int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return nil, 0, false
	}
	port, err := strconv.ParseUint(parts[1], 16, 16)
	if err != nil {
		return nil, 0, false
	}
	raw, err := hex.DecodeString(parts[0])
	if err != nil {
		return nil, 0, false
	}
	if v6 {
		if len(raw) != 16 {
			return nil, 0, false
		}
		for i := 0; i < 16; i += 4 {
			raw[i], raw[i+3] = raw[i+3], raw[i]
			raw[i+1], raw[i+2] = raw[i+2], raw[i+1]
		}
		return net.IP(raw), int(port), true
	}
	if len(raw) != 4 {
		return nil, 0, false
	}
	raw[0], raw[3] = raw[3], raw[0]
	raw[1], raw[2] = raw[2], raw[1]
	return net.IP(raw), int(port), true
}

func readComm(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
