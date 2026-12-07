// Package model 定义采集数据与 API JSON 契约，是前后端唯一的数据结构来源。
//
// 本包不依赖任何其他内部包，是分层架构的最底层：collect / health / alert / probe / server
// 都只通过这里的类型互相传递数据。所有结构体的 JSON tag 即前端契约，改动需同步 web/ 前端。
package model

// Host 主机静态信息，启动时采集一次。
type Host struct {
	Name   string `json:"name"`
	OS     string `json:"os"`
	Kernel string `json:"kernel"`
	Cores  int    `json:"cores"`
}

// CPU 使用率，Pct 为总计，Cores 为逐核。
type CPU struct {
	Pct   float64   `json:"pct"`
	Cores []float64 `json:"cores"`
}

// Mem 内存与交换分区，单位均为字节。
type Mem struct {
	Total     uint64  `json:"total"`
	Used      uint64  `json:"used"`
	Available uint64  `json:"available"`
	Buffers   uint64  `json:"buffers"`
	Cached    uint64  `json:"cached"`
	Pct       float64 `json:"pct"`
	SwapTotal uint64  `json:"swap_total"`
	SwapUsed  uint64  `json:"swap_used"`
	SwapPct   float64 `json:"swap_pct"`
}

// Disk 单个真实块设备挂载点。
type Disk struct {
	Device    string  `json:"device"`
	Mount     string  `json:"mount"`
	FSType    string  `json:"fstype"`
	Total     uint64  `json:"total"`
	Used      uint64  `json:"used"`
	Avail     uint64  `json:"avail"`
	Pct       float64 `json:"pct"`
	Inodes    uint64  `json:"inodes_total"`
	InodeUse  uint64  `json:"inodes_used"`
	InodePct  float64 `json:"inodes_pct"`
	ReadRate  float64 `json:"read_rate"`  // 字节/秒
	WriteRate float64 `json:"write_rate"` // 字节/秒
	ReadIOPS  float64 `json:"read_iops"`
	WriteIOPS float64 `json:"write_iops"`
	Util      float64 `json:"util"` // 设备繁忙度百分比
}

// IfaceAddr 网卡上的一个 IP 地址，Addr 含前缀长度，如 192.168.1.2/24。
type IfaceAddr struct {
	Family string `json:"family"` // inet / inet6
	Addr   string `json:"addr"`
}

// NetIf 单网卡速率、累计流量与静态信息。
type NetIf struct {
	Name     string      `json:"name"`
	Excluded bool        `json:"excluded"` // 被 net.exclude 排除出聚合
	State    string      `json:"state"`    // up / down / unknown
	MAC      string      `json:"mac"`
	MTU      int         `json:"mtu"`
	Speed    int64       `json:"speed"` // Mbps，-1 表示未知
	Addrs    []IfaceAddr `json:"addrs"`
	RxRate   float64     `json:"rx_rate"`
	TxRate   float64     `json:"tx_rate"`
	RxTotal  uint64      `json:"rx_total"`
	TxTotal  uint64      `json:"tx_total"`
	RxErr    uint64      `json:"rx_err"`
	TxErr    uint64      `json:"tx_err"`
	RxDrop   uint64      `json:"rx_drop"`
	TxDrop   uint64      `json:"tx_drop"`
	RxPeak   float64     `json:"rx_peak"` // 观测到的接收速率峰值
	TxPeak   float64     `json:"tx_peak"`
	RxUtil   float64     `json:"rx_util"` // 接收利用率百分比，-1 表示速率未知
	TxUtil   float64     `json:"tx_util"`
}

// PublicIP 是网卡上直接配置的公网地址（不含前缀长度）。
type PublicIP struct {
	Family string `json:"family"` // ipv4 / ipv6
	Addr   string `json:"addr"`
	Iface  string `json:"iface"`
}

// NATInfo 是 STUN 探测得到的 NAT 类型与出口映射。
// Type: none 无 NAT；cone 锥形（NAT1-3）；symmetric 对称 NAT（NAT4）；
// unknown 未知；disabled 未启用。
type NATInfo struct {
	Enabled    bool   `json:"enabled"`
	Checked    bool   `json:"checked"`
	BehindNAT  bool   `json:"behind_nat"`
	Type       string `json:"type"`
	MappedIP   string `json:"mapped_ip"`
	MappedPort int    `json:"mapped_port"`
	LocalIP    string `json:"local_ip"`
	Iface      string `json:"iface"`
	ServersOK  int    `json:"servers_ok"`
	Servers    int    `json:"servers_total"`
	Error      string `json:"error"`
	CheckedAt  int64  `json:"checked_at"`
}

// Net 网络聚合数据，速率单位字节/秒。
type Net struct {
	RxRate  float64          `json:"rx_rate"`
	TxRate  float64          `json:"tx_rate"`
	RxTotal uint64           `json:"rx_total"`
	TxTotal uint64           `json:"tx_total"`
	Ifaces  map[string]NetIf `json:"ifaces"`
	// PublicIPs 仅包含网卡上直接配置的公网地址；NAT 出口 IP 无法从本机获知。
	PublicIPs []PublicIP `json:"public_ips"`
	NAT       NATInfo    `json:"nat"`
}

// Tasks 来自 /proc/loadavg 第四列，为可运行线程数/总线程数。
type Tasks struct {
	Running int `json:"running"`
	Total   int `json:"total"`
}

// Snapshot 一次完整的基础指标快照。
type Snapshot struct {
	Ts       int64      `json:"ts"`
	Interval int        `json:"interval"`
	Host     Host       `json:"host"`
	CPU      CPU        `json:"cpu"`
	Mem      Mem        `json:"mem"`
	Disks    []Disk     `json:"disks"`
	Net      Net        `json:"net"`
	Load     [3]float64 `json:"load"`
	Tasks    Tasks      `json:"tasks"`
	Uptime   float64    `json:"uptime"`
}

// Proc 进程条目。
type Proc struct {
	PID     int     `json:"pid"`
	User    string  `json:"user"`
	Name    string  `json:"name"`
	CPU     float64 `json:"cpu"`
	Mem     float64 `json:"mem"`
	RSS     uint64  `json:"rss"`
	Threads int     `json:"threads"`
	State   string  `json:"state"`
	Cmd     string  `json:"cmd"`

	// WaitChan 是内核等待点（/proc/<pid>/wchan），如 futex_wait、mutex_lock；为空表示正在运行或无权限。
	WaitChan string `json:"wait_chan,omitempty"`
	// StateSec 是当前状态已持续的秒数，用于识别长期卡在 D 状态的进程。
	StateSec int64 `json:"state_seconds,omitempty"`
	// Stuck 为真表示该进程疑似卡死或死锁。
	Stuck bool `json:"stuck,omitempty"`
	// StuckReason 说明判定卡死的依据。
	StuckReason string `json:"stuck_reason,omitempty"`
}

// KillAction 表示终止进程的方式。
type KillAction string

const (
	// KillTerm 发送 SIGTERM，请求进程优雅退出。
	KillTerm KillAction = "term"
	// KillKill 发送 SIGKILL，强制终止进程。
	KillKill KillAction = "kill"
)

// ProcList 进程接口响应。
type ProcList struct {
	Ts    int64  `json:"ts"`
	Items []Proc `json:"items"`
}

// Listener 是处于监听状态的套接字。
type Listener struct {
	Proto   string `json:"proto"`
	Addr    string `json:"addr"`
	Port    int    `json:"port"`
	Exposed bool   `json:"exposed"` // 绑定非回环、非组播地址，可能对网络可达
	Inode   uint64 `json:"inode"`
	User    string `json:"user"`
	PID     int    `json:"pid"` // 0 表示无权限获取
	Process string `json:"process"`
}

// ConnState 某个 TCP 状态的连接数。
type ConnState struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Service 是配置中指定的 systemd 单元状态。
type Service struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Load        string `json:"load"`
	Active      string `json:"active"`
	Sub         string `json:"sub"`
	UnitFile    string `json:"unit_file"`
	Since       int64  `json:"since"` // 进入当前状态的时间（Unix 秒），0 表示未知
	MainPID     int    `json:"main_pid"`
	Memory      uint64 `json:"memory"`
	Restarts    int    `json:"restarts"`
}

// ServiceList 服务状态接口响应。
type ServiceList struct {
	Ts    int64     `json:"ts"`
	Items []Service `json:"items"`
}

// LogChunk 是一次日志增量读取结果，Offset 为下一段的起始字节。
type LogChunk struct {
	Name      string `json:"name"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated"`
}

// ProcDetail 单个进程的只读详情，字段取不到时为空或 0。
// ProcDetail 汇总 /proc/<pid> 下的只读信息。权限不足的字段留空，不影响其余部分。
type ProcDetail struct {
	PID        int     `json:"pid"`
	PPID       int     `json:"ppid"`
	Name       string  `json:"name"`
	User       string  `json:"user"`
	State      string  `json:"state"`
	Threads    int     `json:"threads"`
	CPU        float64 `json:"cpu"`
	MemPct     float64 `json:"mem"`
	RSS        uint64  `json:"rss"`
	VMSize     uint64  `json:"vm_size"`
	Swap       uint64  `json:"swap"`
	Started    int64   `json:"started"`
	UptimeSec  int64   `json:"uptime_seconds"`
	FDs        int     `json:"fds"`
	ReadBytes  uint64  `json:"read_bytes"`
	WriteBytes uint64  `json:"write_bytes"`
	Exe        string  `json:"exe"`
	Cwd        string  `json:"cwd"`
	Cmd        string  `json:"cmd"`
	Cgroup     string  `json:"cgroup"`

	// WaitChan 是内核等待点，用于定位卡死/死锁进程。
	WaitChan string `json:"wait_chan,omitempty"`
	// StateSec 是当前状态已持续的秒数。
	StateSec int64 `json:"state_seconds,omitempty"`
	// Stuck 为真表示该进程疑似卡死或死锁。
	Stuck bool `json:"stuck,omitempty"`
	// StuckReason 说明判定卡死的依据。
	StuckReason string `json:"stuck_reason,omitempty"`
	// BlockedBy 列出该进程正在等待的文件锁持有者（PID），来自 /proc/locks。
	BlockedBy []int `json:"blocked_by,omitempty"`
}

// ProbeResult 单个拨测目标的最近一次结果。
type ProbeResult struct {
	Name      string  `json:"name"`
	Type      string  `json:"type"`
	Target    string  `json:"target"`
	OK        bool    `json:"ok"`
	Status    int     `json:"status"`
	LatencyMs float64 `json:"latency_ms"`
	CertDays  int     `json:"cert_days"`
	Error     string  `json:"error"`
	Ts        int64   `json:"ts"`
}

// ProbeList 拨测结果接口响应。
type ProbeList struct {
	Ts    int64         `json:"ts"`
	Items []ProbeResult `json:"items"`
}

// TrendPoint 单个历史采样点，速率单位为字节/秒。
type TrendPoint struct {
	Ts   int64   `json:"ts"`
	CPU  float64 `json:"cpu"`
	Mem  float64 `json:"mem"`
	Load float64 `json:"load"`
	Rx   float64 `json:"rx"`
	Tx   float64 `json:"tx"`
}

// Trend 历史趋势响应。
type Trend struct {
	Interval int          `json:"interval"`
	Points   []TrendPoint `json:"points"`
}

// AlertRuleStatus 单条规则当前状态。
type AlertRuleStatus struct {
	Name      string  `json:"name"`
	Metric    string  `json:"metric"`
	Severity  string  `json:"severity"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	Value     float64 `json:"value"`
	Firing    bool    `json:"firing"`
	Since     int64   `json:"since"` // 条件开始成立的 Unix 秒，0 表示当前不成立
}

// AlertEvent 最近一次告警事件。
type AlertEvent struct {
	Ts        int64   `json:"ts"`
	Rule      string  `json:"rule"`
	Severity  string  `json:"severity"`
	State     string  `json:"state"` // firing / resolved
	Value     float64 `json:"value"`
	Threshold float64 `json:"threshold"`
	Message   string  `json:"message"`
}

// AlertState 告警中心快照。
type AlertState struct {
	Ts      int64             `json:"ts"`
	Firing  int               `json:"firing"`
	Webhook bool              `json:"webhook"`
	Rules   []AlertRuleStatus `json:"rules"`
	Events  []AlertEvent      `json:"events"`
}

// NetInfo 网络页快照：监听端口、连接状态、网卡、路由、DNS、邻居与套接字。
type NetInfo struct {
	Ts        int64       `json:"ts"`
	Listeners []Listener  `json:"listeners"`
	TCP       []ConnState `json:"tcp"`
	Total     int         `json:"total"`

	Interfaces []NetIf    `json:"interfaces"`
	Routes     []NetRoute `json:"routes"`
	DNS        DNSInfo    `json:"dns"`
	ARP        []ARPEntry `json:"arp"`
	SockStat   SockStat   `json:"sockstat"`
	Conntrack  Conntrack  `json:"conntrack"`
	PublicIPs  []PublicIP `json:"public_ips"`
	NAT        NATInfo    `json:"nat"`
}

// NetRoute 一条路由表记录。Gateway 为空表示直连路由。
type NetRoute struct {
	Family      string `json:"family"`      // ipv4 / ipv6
	Destination string `json:"destination"` // 目标网段，默认路由为 0.0.0.0/0 或 ::/0
	Gateway     string `json:"gateway"`
	Iface       string `json:"iface"`
	Metric      int    `json:"metric"`
	Default     bool   `json:"default"`
}

// DNSInfo 来自 /etc/resolv.conf。
type DNSInfo struct {
	Servers []string `json:"servers"`
	Search  []string `json:"search"`
	Source  string   `json:"source"`
}

// ARPEntry 邻居表中的一条记录。
type ARPEntry struct {
	IP    string `json:"ip"`
	MAC   string `json:"mac"`
	Iface string `json:"iface"`
	State string `json:"state"` // reachable / permanent / incomplete
}

// SockStat 来自 /proc/net/sockstat 与 sockstat6 的套接字用量。
type SockStat struct {
	Sockets     int `json:"sockets"`
	TCPInUse    int `json:"tcp_inuse"`
	TCPOrphan   int `json:"tcp_orphan"`
	TCPTimeWait int `json:"tcp_timewait"`
	UDPInUse    int `json:"udp_inuse"`
	TCP6InUse   int `json:"tcp6_inuse"`
	UDP6InUse   int `json:"udp6_inuse"`
}

// Conntrack 连接跟踪表用量；内核未启用时 Available 为 false。
type Conntrack struct {
	Available bool    `json:"available"`
	Count     uint64  `json:"count"`
	Max       uint64  `json:"max"`
	Pct       float64 `json:"pct"`
}

// HealthCheck 一条健康检查结果，Level 为 info/warn/crit。
type HealthCheck struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Level  string `json:"level"`
	Value  string `json:"value,omitempty"`
	Detail string `json:"detail,omitempty"`
	Advice string `json:"advice,omitempty"`
}

// HealthReport 一次系统健康评估结果。
// Checks 包含正常项与异常项，Issues 只统计 warn/crit。
type HealthReport struct {
	Ts        int64         `json:"ts"`
	Ready     bool          `json:"ready"`
	Score     int           `json:"score"`
	Grade     string        `json:"grade"`      // healthy/notice/risk/critical/unknown
	GradeText string        `json:"grade_text"` // 健康/注意/风险/严重/评估中
	Issues    int           `json:"issues"`
	Checks    []HealthCheck `json:"checks"`
}
