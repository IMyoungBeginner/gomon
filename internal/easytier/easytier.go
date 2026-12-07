// Package easytier 封装 easytier-cli 的调用与输出解析，用于展示本机 EasyTier
// 组网状态、管理连接器（connector）以及安装/卸载 EasyTier 本体。
//
// 实现方式为调用外部 easytier-cli 进程并解析其 JSON 输出，不引入 SDK 依赖。
// 安全约束：node config 的输出包含 network_secret 等敏感字段，本包在解析阶段
// 即丢弃，绝不下发到前端。
package easytier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 默认 RPC portal 地址，与 easytier-cli 的内置默认值一致。
const defaultRPCPortal = "127.0.0.1:15888"

// 默认 CLI 可执行文件名。
const defaultCLI = "easytier-cli"

// ErrNotInstalled 表示未找到 easytier-cli 可执行文件。
var ErrNotInstalled = errors.New("未找到 easytier-cli，请确认已安装 EasyTier")

// ErrUnavailable 表示 easytier-core 未运行或 RPC 端口不可达。
var ErrUnavailable = errors.New("easytier-core 未运行或 RPC 端口不可达")

// Manager 调用 easytier-cli 获取组网信息。
type Manager struct {
	// cli 为 easytier-cli 可执行文件路径。
	cli string
	// rpcPortal 为 easytier-core 的 RPC 地址，形如 127.0.0.1:15888。
	rpcPortal string
	// timeout 为单次 CLI 调用的超时。
	timeout time.Duration
}

// Option 用于定制 Manager。
type Option func(*Manager)

// WithCLI 指定 easytier-cli 的可执行文件路径。
func WithCLI(path string) Option {
	return func(m *Manager) {
		if strings.TrimSpace(path) != "" {
			m.cli = strings.TrimSpace(path)
		}
	}
}

// WithRPCPortal 指定 easytier-core 的 RPC 地址。
func WithRPCPortal(addr string) Option {
	return func(m *Manager) {
		if strings.TrimSpace(addr) != "" {
			m.rpcPortal = strings.TrimSpace(addr)
		}
	}
}

// WithTimeout 指定单次 CLI 调用超时。
func WithTimeout(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.timeout = d
		}
	}
}

// New 创建 Manager。cliPath 为空时使用 PATH 中的 easytier-cli。
func New(cliPath, rpcPortal string) *Manager {
	m := &Manager{
		cli:       defaultCLI,
		rpcPortal: defaultRPCPortal,
		timeout:   10 * time.Second,
	}
	if strings.TrimSpace(cliPath) != "" {
		m.cli = strings.TrimSpace(cliPath)
	}
	if strings.TrimSpace(rpcPortal) != "" {
		m.rpcPortal = strings.TrimSpace(rpcPortal)
	}
	return m
}

// Available 报告 easytier-cli 是否可用，用于判断是否展示模块入口。
func (m *Manager) Available() bool {
	_, err := exec.LookPath(m.cli)
	return err == nil
}

// forkMu 串行化本包内所有外部进程调用。
//
// 面板一次刷新会并发请求多个接口，每个接口都会 fork 一个外部进程
// （easytier-cli / easytier-core / systemctl）。fork 会触发写时复制内存翻倍，
// 在 systemd 的 MemoryMax 上限下并发 fork 容易让子进程被内核杀掉
// （Rust 运行时表现为 abort，退出码 134）。串行化可消除这种内存峰值。
var forkMu sync.Mutex

// run 执行 easytier-cli 并返回标准输出。
func (m *Manager) run(ctx context.Context, args ...string) ([]byte, error) {
	forkMu.Lock()
	defer forkMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	full := append([]string{"-p", m.rpcPortal, "-o", "json"}, args...)
	cmd := exec.CommandContext(ctx, m.cli, full...)
	// CLI 的错误信息输出到 stderr，这里单独捕获以便给出可读提示。
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: 执行 %s 超时", ErrUnavailable, m.cli)
		}
		if errors.Is(err, exec.ErrNotFound) {
			return nil, ErrNotInstalled
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, firstLine(msg))
	}
	return out, nil
}

// firstLine 取第一行，避免 CLI 多行错误信息撑满提示。
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// Node 是本机节点状态。
type Node struct {
	PeerID    uint32   `json:"peer_id"`
	Hostname  string   `json:"hostname"`
	Version   string   `json:"version"`
	IPv4      string   `json:"ipv4_addr"`
	Instance  string   `json:"inst_id"`
	Listeners []string `json:"listeners"`
	// NetworkName 为组网名称，来自 config 中的 network_identity。
	NetworkName string `json:"network_name"`
	// VirtualIP 为去掉掩码的虚拟 IP，如 10.126.126.1/24 解析为 10.126.126.1。
	// 组网内访问本机即使用该地址，是「面板不经公网暴露」的基础。
	VirtualIP string `json:"virtual_ip"`
	// PublicIP 为 STUN 探测到的公网地址。
	PublicIP string `json:"public_ip"`
	// NATType 为 NAT 穿透类型描述。
	NATType string `json:"nat_type"`
	// StunUpdated 为 STUN 信息的最近更新时间（Unix 秒）。
	StunUpdated int64 `json:"stun_updated"`
	// IsPublicServer 表示当前节点是否为公共服务器。
	IsPublicServer bool `json:"is_public_server"`
}

// rawNode 对应 easytier-cli node 的 JSON 输出。
type rawNode struct {
	PeerID    uint32   `json:"peer_id"`
	Hostname  string   `json:"hostname"`
	Version   string   `json:"version"`
	IPv4      string   `json:"ipv4_addr"`
	Instance  string   `json:"inst_id"`
	Listeners []string `json:"listeners"`
	Config    string   `json:"config"`
	Feature   struct {
		IsPublicServer bool `json:"is_public_server"`
	} `json:"feature_flag"`
	Stun stunInfo `json:"stun_info"`
}

// stunInfo 是 STUN 探测结果。
type stunInfo struct {
	UDPNatType int      `json:"udp_nat_type"`
	PublicIP   []string `json:"public_ip"`
	LastUpdate int64    `json:"last_update_time"`
}

// Node 查询本机节点状态。
//
// 注意：CLI 的 config 字段含 network_secret，此处只从中解析网络名，
// 其余内容一律丢弃，避免密钥泄漏到前端。
func (m *Manager) Node(ctx context.Context) (Node, error) {
	out, err := m.run(ctx, "node")
	if err != nil {
		return Node{}, err
	}
	var raw rawNode
	if err := json.Unmarshal(out, &raw); err != nil {
		return Node{}, fmt.Errorf("解析 node 输出失败: %w", err)
	}

	node := Node{
		PeerID:         raw.PeerID,
		Hostname:       raw.Hostname,
		Version:        raw.Version,
		IPv4:           raw.IPv4,
		VirtualIP:      ParseVirtualIP(raw.IPv4),
		Instance:       raw.Instance,
		Listeners:      raw.Listeners,
		NetworkName:    parseNetworkName(raw.Config),
		PublicIP:       firstString(raw.Stun.PublicIP),
		StunUpdated:    raw.Stun.LastUpdate,
		IsPublicServer: raw.Feature.IsPublicServer,
	}
	node.NATType = natTypeLabel(raw.Stun.UDPNatType)
	return node, nil
}

// ParseVirtualIP 从带掩码的地址中取出虚拟 IP，如 "10.126.126.1/24" → "10.126.126.1"。
// 无法解析时返回空字符串。
func ParseVirtualIP(addr string) string {
	if addr == "" {
		return ""
	}
	if i := strings.Index(addr, "/"); i >= 0 {
		addr = addr[:i]
	}
	addr = strings.TrimSpace(addr)
	if net.ParseIP(addr) == nil {
		return ""
	}
	return addr
}

// VirtualIP 返回本机的 EasyTier 虚拟 IP（不含掩码）。
//
// 面板若要只经组网访问、不直接暴露在公网，就监听该地址。
// 未安装 easytier-cli 或 core 未运行时返回错误。
func (m *Manager) VirtualIP(ctx context.Context) (string, error) {
	node, err := m.Node(ctx)
	if err != nil {
		return "", err
	}
	if node.VirtualIP == "" {
		return "", fmt.Errorf("%w: 节点未分配虚拟 IP", ErrUnavailable)
	}
	return node.VirtualIP, nil
}

// parseNetworkName 从 config 文本中取出 network_identity.network_name。
//
// config 是 TOML 文本，示例：
//
//	[network_identity]
//	network_name = "YHome"
//	network_secret = "xxx"
//
// 只按行匹配 network_name，避免把 network_secret 解析出来。
func parseNetworkName(config string) string {
	inSection := false
	for _, line := range strings.Split(config, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inSection = strings.HasPrefix(line, "[network_identity]")
			continue
		}
		if !inSection {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "network_name" {
			continue
		}
		val = strings.TrimSpace(val)
		if i := strings.Index(val, "#"); i >= 0 {
			val = strings.TrimSpace(val[:i])
		}
		val = strings.Trim(val, `"'`)
		if val != "" {
			return val
		}
	}
	return ""
}

// Peer 是一个组网节点的对端信息。
type Peer struct {
	PeerID      uint32 `json:"peer_id"`
	Hostname    string `json:"hostname"`
	IPv4        string `json:"ipv4"`
	Cost        string `json:"cost"`
	Latency     string `json:"latency"`
	LossRate    string `json:"loss_rate"`
	RxBytes     string `json:"rx_bytes"`
	TxBytes     string `json:"tx_bytes"`
	TunnelProto string `json:"tunnel_proto"`
	NATType     string `json:"nat_type"`
	Version     string `json:"version"`
}

// Peers 查询组网内的对端列表。
func (m *Manager) Peers(ctx context.Context) ([]Peer, error) {
	out, err := m.run(ctx, "peer")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Cidr        string `json:"cidr"`
		IPv4        string `json:"ipv4"`
		Hostname    string `json:"hostname"`
		Cost        string `json:"cost"`
		LatMS       string `json:"lat_ms"`
		LossRate    string `json:"loss_rate"`
		RxBytes     string `json:"rx_bytes"`
		TxBytes     string `json:"tx_bytes"`
		TunnelProto string `json:"tunnel_proto"`
		NATType     string `json:"nat_type"`
		ID          string `json:"id"`
		Version     string `json:"version"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("解析 peer 输出失败: %w", err)
	}

	peers := make([]Peer, 0, len(raw))
	for _, r := range raw {
		p := Peer{
			Hostname:    r.Hostname,
			IPv4:        r.IPv4,
			Cost:        r.Cost,
			Latency:     r.LatMS,
			LossRate:    r.LossRate,
			RxBytes:     r.RxBytes,
			TxBytes:     r.TxBytes,
			TunnelProto: r.TunnelProto,
			NATType:     r.NATType,
			Version:     r.Version,
		}
		// CLI 以字符串返回 peer id，非数字时留空。
		if id, err := strconv.ParseUint(r.ID, 10, 32); err == nil {
			p.PeerID = uint32(id)
		}
		peers = append(peers, p)
	}
	return peers, nil
}

// Route 是一条路由表项。
type Route struct {
	IPv4     string `json:"ipv4"`
	PeerID   uint32 `json:"peer_id"`
	Hostname string `json:"hostname"`
	Cost     string `json:"cost"`
	NextHop  string `json:"next_hop"`
}

// Routes 查询路由表。
func (m *Manager) Routes(ctx context.Context) ([]Route, error) {
	out, err := m.run(ctx, "route")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		IPv4     string `json:"ipv4"`
		PeerID   uint32 `json:"peer_id"`
		Hostname string `json:"hostname"`
		Cost     string `json:"cost"`
		NextHop  string `json:"next_hop"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("解析 route 输出失败: %w", err)
	}
	routes := make([]Route, 0, len(raw))
	for _, r := range raw {
		routes = append(routes, Route{
			IPv4:     r.IPv4,
			PeerID:   r.PeerID,
			Hostname: r.Hostname,
			Cost:     r.Cost,
			NextHop:  r.NextHop,
		})
	}
	return routes, nil
}

// Traffic 是组网的流量统计。
type Traffic struct {
	// RxBytes / TxBytes 为累计字节数。
	RxBytes uint64 `json:"rx_bytes"`
	TxBytes uint64 `json:"tx_bytes"`
}

// Stats 查询组网流量统计。
//
// CLI 的 stats 输出为扁平指标列表，这里只取 traffic_bytes_rx / traffic_bytes_tx
// 两个总量指标；压缩与按实例拆分的指标暂不展示。
func (m *Manager) Stats(ctx context.Context) (Traffic, error) {
	out, err := m.run(ctx, "stats")
	if err != nil {
		return Traffic{}, err
	}
	var raw []struct {
		Name  string  `json:"name"`
		Value float64 `json:"value"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return Traffic{}, fmt.Errorf("解析 stats 输出失败: %w", err)
	}

	var t Traffic
	for _, r := range raw {
		switch r.Name {
		case "traffic_bytes_rx":
			t.RxBytes += uint64(r.Value)
		case "traffic_bytes_tx":
			t.TxBytes += uint64(r.Value)
		}
	}
	return t, nil
}

// Connector 是一个对外连接器。
type Connector struct {
	URL string `json:"url"`
	// Status 为连接状态码，0 表示已连接。
	Status int `json:"status"`
}

// Connectors 查询当前的连接器列表。
func (m *Manager) Connectors(ctx context.Context) ([]Connector, error) {
	out, err := m.run(ctx, "connector", "list")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		URL struct {
			URL string `json:"url"`
		} `json:"url"`
		Status int `json:"status"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("解析 connector list 输出失败: %w", err)
	}
	list := make([]Connector, 0, len(raw))
	for _, r := range raw {
		list = append(list, Connector{URL: r.URL.URL, Status: r.Status})
	}
	return list, nil
}

// AddConnector 添加一个连接器，url 形如 tcp://1.2.3.4:11010。
func (m *Manager) AddConnector(ctx context.Context, url string) error {
	_, err := m.run(ctx, "connector", "add", url)
	return err
}

// RemoveConnector 移除一个连接器。
func (m *Manager) RemoveConnector(ctx context.Context, url string) error {
	_, err := m.run(ctx, "connector", "remove", url)
	return err
}

// natTypeLabel 把 STUN 的 NAT 类型数值转为可读描述。
//
// 取值参考 EasyTier 的 NatType 枚举：0 未知、1 OpenInternet、2 NoPAT、
// 3 FullCone、4 Restricted、5 PortRestricted、6 SymmetricUDPFirewall。
func natTypeLabel(t int) string {
	switch t {
	case 0:
		return "未知"
	case 1:
		return "OpenInternet"
	case 2:
		return "NoPAT"
	case 3:
		return "FullCone"
	case 4:
		return "Restricted"
	case 5:
		return "PortRestricted"
	case 6:
		return "SymmetricUDPFirewall"
	default:
		return "未知"
	}
}

// firstString 取第一个非空字符串。
func firstString(list []string) string {
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
