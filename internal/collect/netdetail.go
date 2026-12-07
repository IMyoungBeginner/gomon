// 网络明细采集：网卡静态信息、路由表、DNS、ARP 表、socket 统计与 conntrack。
//
// 这类数据变化慢，因此整体按 netDetailTTL（15 秒）缓存；解析逻辑拆成独立纯函数
// （parseIPv4Routes / parseResolvConf / parseARP / parseSockStat 等）便于单测。
package collect

import (
	"bufio"
	"encoding/hex"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gomon/internal/model"
)

// netDetailTTL 是路由、DNS、ARP 等慢变信息的缓存时间。
const netDetailTTL = 15 * time.Second

// ifaceStatic 是网卡上变化缓慢的属性。
type ifaceStatic struct {
	state string
	mac   string
	mtu   int
	speed int64 // Mbps，-1 表示未知
	addrs []model.IfaceAddr
}

// netDetail 缓存网卡静态属性、路由、DNS、邻居、套接字与 conntrack。
type netDetail struct {
	mu      sync.Mutex
	expires time.Time
	ifaces  map[string]ifaceStatic
	routes  []model.NetRoute
	dns     model.DNSInfo
	arp     []model.ARPEntry
	sock    model.SockStat
	conn    model.Conntrack
}

// ifacesSnapshot 返回网卡静态信息，命中缓存时直接复用。
func (d *netDetail) ifacesSnapshot(now time.Time) map[string]ifaceStatic {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refreshLocked(now)
	return d.ifaces
}

// snapshot 返回除实时速率外的网络详情。
func (d *netDetail) snapshot() ([]model.NetRoute, model.DNSInfo, []model.ARPEntry, model.SockStat, model.Conntrack) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refreshLocked(time.Now())
	return d.routes, d.dns, d.arp, d.sock, d.conn
}

func (d *netDetail) refreshLocked(now time.Time) {
	if !d.expires.IsZero() && now.Before(d.expires) {
		return
	}
	d.ifaces = readIfaces()
	d.routes = readRoutes()
	d.dns = readResolvConf("/etc/resolv.conf")
	d.arp = readARP()
	d.sock = readSockStat()
	d.conn = readConntrack()
	d.expires = now.Add(netDetailTTL)
}

// readIfaces 通过标准库读取网卡地址与状态，速率上限来自 sysfs。
func readIfaces() map[string]ifaceStatic {
	out := map[string]ifaceStatic{}
	ifs, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, it := range ifs {
		st := ifaceStatic{
			mac:   it.HardwareAddr.String(),
			mtu:   it.MTU,
			speed: readIfaceSpeed(it.Name),
			state: readOperState(it.Name),
		}
		// operstate 对回环/隧道可能为 unknown，此时回退到接口标志位。
		if st.state != "up" && st.state != "down" {
			if it.Flags&net.FlagUp != 0 {
				st.state = "up"
			} else {
				st.state = "down"
			}
		}
		addrs, err := it.Addrs()
		if err == nil {
			for _, a := range addrs {
				s := a.String()
				family := "inet"
				if strings.Contains(s, ":") {
					family = "inet6"
				}
				st.addrs = append(st.addrs, model.IfaceAddr{Family: family, Addr: s})
			}
		}
		out[it.Name] = st
	}
	return out
}

// publicIPsFromIfaces 从网卡地址中挑出公网地址，IPv4 优先，按网卡与地址排序。
func publicIPsFromIfaces(static map[string]ifaceStatic) []model.PublicIP {
	out := make([]model.PublicIP, 0, 2)
	seen := map[string]bool{}
	for name, st := range static {
		for _, a := range st.addrs {
			host := a.Addr
			if i := strings.IndexByte(host, '/'); i >= 0 {
				host = host[:i]
			}
			ip := net.ParseIP(host)
			if ip == nil || seen[host] || !isPublicIP(ip) {
				continue
			}
			seen[host] = true
			family := "ipv4"
			if strings.Contains(host, ":") {
				family = "ipv6"
			}
			out = append(out, model.PublicIP{Family: family, Addr: host, Iface: name})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Family != out[j].Family {
			return out[i].Family == "ipv4"
		}
		if out[i].Iface != out[j].Iface {
			return out[i].Iface < out[j].Iface
		}
		return out[i].Addr < out[j].Addr
	})
	return out
}

// isPublicIP 判断地址是否为可直接路由的公网地址，排除私网、回环、
// 链路本地、组播、CGNAT 100.64/10 与保留/文档网段。
func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() ||
		ip.IsUnspecified() || ip.IsPrivate() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0:
			return false
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10 CGNAT
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 2: // TEST-NET-1
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // 198.18.0.0/15
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100: // TEST-NET-2
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113: // TEST-NET-3
			return false
		case v4[0] >= 240: // 240.0.0.0/4 保留与广播
			return false
		}
		return true
	}
	if !ip.IsGlobalUnicast() {
		return false
	}
	// 2001:db8::/32 为文档地址。
	if len(ip) == net.IPv6len && ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}

// readOperState 读取内核记录的运行状态，虚拟网卡可能缺失。
func readOperState(name string) string {
	b, err := os.ReadFile("/sys/class/net/" + name + "/operstate")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// readIfaceSpeed 读取链路速率（Mbps），虚拟网卡通常不支持，返回 -1。
func readIfaceSpeed(name string) int64 {
	b, err := os.ReadFile("/sys/class/net/" + name + "/speed")
	if err != nil {
		return -1
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || v <= 0 {
		return -1
	}
	return v
}

// readRoutes 合并 IPv4 与 IPv6 路由表。
func readRoutes() []model.NetRoute {
	out := make([]model.NetRoute, 0, 32)
	out = append(out, readRouteFile("/proc/net/route", false)...)
	out = append(out, readRouteFile("/proc/net/ipv6_route", true)...)
	if len(out) > 256 {
		out = out[:256]
	}
	return out
}

func readRouteFile(path string, v6 bool) []model.NetRoute {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if v6 {
		return parseIPv6Routes(f)
	}
	return parseIPv4Routes(f)
}

// parseIPv4Routes 解析 /proc/net/route，地址字段为 4 字节小端十六进制。
func parseIPv4Routes(r io.Reader) []model.NetRoute {
	out := make([]model.NetRoute, 0, 16)
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&0x1 == 0 {
			continue
		}
		dst, ok := parseIPv4Hex(f[1])
		mask, okMask := parseIPv4Hex(f[7])
		if !ok || !okMask {
			continue
		}
		metric, _ := strconv.Atoi(f[6])
		ipMask := net.IPMask(mask.To4())
		prefix, _ := ipMask.Size()
		dest := dst.Mask(ipMask)
		if dest.IsMulticast() {
			continue
		}
		entry := model.NetRoute{
			Family:      "ipv4",
			Destination: dest.String() + "/" + strconv.Itoa(prefix),
			Iface:       f[0],
			Metric:      metric,
			Default:     prefix == 0 && dest.Equal(net.IPv4zero),
		}
		if gw, ok := parseIPv4Hex(f[2]); ok && !gw.Equal(net.IPv4zero) {
			entry.Gateway = gw.String()
		}
		out = append(out, entry)
	}
	return out
}

// parseIPv6Routes 解析 /proc/net/ipv6_route 的固定列格式。
func parseIPv6Routes(r io.Reader) []model.NetRoute {
	out := make([]model.NetRoute, 0, 16)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		flags, err := strconv.ParseUint(f[8], 16, 32)
		if err != nil || flags&0x1 == 0 {
			continue
		}
		dst := parseIPv6Hex(f[0])
		if dst == nil || dst.IsMulticast() {
			continue
		}
		prefix, _ := strconv.ParseUint(f[1], 16, 8)
		metric, _ := strconv.ParseUint(f[5], 16, 32)
		entry := model.NetRoute{
			Family:      "ipv6",
			Destination: dst.String() + "/" + strconv.Itoa(int(prefix)),
			Iface:       f[9],
			Metric:      int(metric),
			Default:     prefix == 0 && dst.IsUnspecified(),
		}
		if gw := parseIPv6Hex(f[4]); gw != nil && !gw.IsUnspecified() {
			entry.Gateway = gw.String()
		}
		out = append(out, entry)
	}
	return out
}

// parseIPv4Hex 将 /proc/net/route 的小端 8 位十六进制转换为 IPv4。
func parseIPv4Hex(s string) (net.IP, bool) {
	if len(s) != 8 {
		return nil, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return nil, false
	}
	return net.IPv4(byte(v), byte(v>>8), byte(v>>16), byte(v>>24)), true
}

// parseIPv6Hex 将 32 位十六进制字符串转换为 IPv6 地址。
func parseIPv6Hex(s string) net.IP {
	if len(s) != 32 {
		return nil
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return nil
	}
	return net.IP(b)
}

func readResolvConf(path string) model.DNSInfo {
	info := model.DNSInfo{Servers: []string{}, Search: []string{}}
	b, err := os.ReadFile(path)
	if err != nil {
		return info
	}
	info = parseResolvConf(b)
	info.Source = path
	return info
}

// parseResolvConf 解析 nameserver/search/domain，忽略注释。
func parseResolvConf(b []byte) model.DNSInfo {
	out := model.DNSInfo{Servers: []string{}, Search: []string{}}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		for _, mark := range []byte{'#', ';'} {
			if i := strings.IndexByte(line, mark); i >= 0 {
				line = strings.TrimSpace(line[:i])
			}
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "nameserver":
			if len(out.Servers) < 8 {
				out.Servers = append(out.Servers, f[1])
			}
		case "search":
			for _, d := range f[1:] {
				if len(out.Search) >= 8 {
					break
				}
				out.Search = append(out.Search, d)
			}
		case "domain":
			if len(out.Search) == 0 {
				out.Search = append(out.Search, f[1])
			}
		}
	}
	return out
}

func readARP() []model.ARPEntry {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return []model.ARPEntry{}
	}
	defer f.Close()
	return parseARP(f)
}

// parseARP 解析 /proc/net/arp，过滤未完成的无效条目。
func parseARP(r io.Reader) []model.ARPEntry {
	out := make([]model.ARPEntry, 0, 16)
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 6 {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(f[2]), "0x"), 16, 32)
		if err != nil {
			continue
		}
		mac := strings.ToLower(f[3])
		if mac == "00:00:00:00:00:00" {
			continue
		}
		state := "incomplete"
		switch {
		case flags&0x4 != 0:
			state = "permanent"
		case flags&0x2 != 0:
			state = "reachable"
		}
		out = append(out, model.ARPEntry{IP: f[0], MAC: mac, Iface: f[5], State: state})
		if len(out) >= 200 {
			break
		}
	}
	return out
}

func readSockStat() model.SockStat {
	var out model.SockStat
	for _, path := range []string{"/proc/net/sockstat", "/proc/net/sockstat6"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		out = mergeSockStat(out, parseSockStat(f))
		_ = f.Close()
	}
	return out
}

// parseSockStat 解析 "TCP: inuse 5 orphan 0 tw 3" 形式的键值对。
func parseSockStat(r io.Reader) model.SockStat {
	var out model.SockStat
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		vals := map[string]int{}
		for i := 1; i+1 < len(f); i += 2 {
			n, err := strconv.Atoi(f[i+1])
			if err != nil {
				continue
			}
			vals[f[i]] = n
		}
		switch strings.TrimSuffix(f[0], ":") {
		case "sockets":
			out.Sockets = vals["used"]
		case "TCP":
			out.TCPInUse = vals["inuse"]
			out.TCPOrphan = vals["orphan"]
			out.TCPTimeWait = vals["tw"]
		case "UDP":
			out.UDPInUse = vals["inuse"]
		case "TCP6":
			out.TCP6InUse = vals["inuse"]
		case "UDP6":
			out.UDP6InUse = vals["inuse"]
		}
	}
	return out
}

func mergeSockStat(a, b model.SockStat) model.SockStat {
	if b.Sockets > 0 {
		a.Sockets = b.Sockets
	}
	if b.TCPInUse > 0 {
		a.TCPInUse = b.TCPInUse
	}
	if b.TCPOrphan > 0 {
		a.TCPOrphan = b.TCPOrphan
	}
	if b.TCPTimeWait > 0 {
		a.TCPTimeWait = b.TCPTimeWait
	}
	if b.UDPInUse > 0 {
		a.UDPInUse = b.UDPInUse
	}
	if b.TCP6InUse > 0 {
		a.TCP6InUse = b.TCP6InUse
	}
	if b.UDP6InUse > 0 {
		a.UDP6InUse = b.UDP6InUse
	}
	return a
}

// readConntrack 读取连接跟踪表用量，内核模块未加载时返回不可用。
func readConntrack() model.Conntrack {
	count, err := readUintFile("/proc/sys/net/netfilter/nf_conntrack_count")
	if err != nil {
		return model.Conntrack{}
	}
	max, err := readUintFile("/proc/sys/net/netfilter/nf_conntrack_max")
	if err != nil || max == 0 {
		return model.Conntrack{}
	}
	ct := model.Conntrack{Available: true, Count: count, Max: max}
	ct.Pct = float64(count) / float64(max) * 100
	return ct
}

func readUintFile(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}
