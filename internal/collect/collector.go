// Package collect 负责从 /proc 与系统调用采集指标，并以原子快照对外发布。
//
// 本包是采集层的总入口：Collector 在独立 goroutine 内按分级间隔采集 CPU / 内存 /
// 磁盘 / 网络 / 进程 / systemd 服务，结果整体写入 atomic.Value，HTTP 与 WebSocket
// 只做无锁读取，实现「单写多读」。
//
// 各采集项拆分到独立文件：
//   - cpu.go / mem.go / disk.go / net.go：基础指标
//   - proc.go / procfs.go / procdetail.go / stuck.go / kill.go：进程相关
//   - netstat.go / netdetail.go / stun.go：网络明细与 NAT 探测
//   - services.go：systemd 单元状态
package collect

import (
	"context"
	"log"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"gomon/internal/alert"
	"gomon/internal/config"
	"gomon/internal/health"
	"gomon/internal/model"
)

// Prober 是拨测数据源，供告警引擎评估 probe 规则。
type Prober interface {
	Results() model.ProbeList
}

// Collector 单 goroutine 采样，HTTP 层通过原子快照无锁读取。
type Collector struct {
	cfg           *config.Config
	host          model.Host
	cpu           cpuSampler
	net           netSampler
	netdetail     netDetail
	netscan       netScanner
	natProber     *natProber
	natState      atomic.Value // model.NATInfo
	ps            procSampler
	diskio        diskIOSampler
	disks         []model.Disk
	memTotal      uint64
	alerts        *alert.Engine
	prober        Prober
	snap          atomic.Value // model.Snapshot
	procs         atomic.Value // procSnapshot
	services      atomic.Value // model.ServiceList
	alertState    atomic.Value // model.AlertState
	healthRep     atomic.Value // model.HealthReport
	prevStat      model.Snapshot
	statEvents    atomic.Value // chan struct{}，关闭通道广播新快照
	procEvents    atomic.Value // chan struct{}，关闭通道广播新进程列表
	serviceEvents atomic.Value // chan struct{}，关闭通道广播服务状态
	alertEvents   atomic.Value // chan struct{}，关闭通道广播告警状态
	exclude       []*regexp.Regexp
	netExclude    []*regexp.Regexp
	trendMu       sync.Mutex
	trend         []model.TrendPoint
}

func New(cfg *config.Config) *Collector {
	c := &Collector{cfg: cfg, host: readHost()}
	for _, p := range cfg.Disk.Exclude {
		re, err := regexp.Compile(p)
		if err != nil {
			log.Printf("忽略无效的磁盘排除正则 %q: %v", p, err)
			continue
		}
		c.exclude = append(c.exclude, re)
	}
	for _, p := range cfg.Net.Exclude {
		re, err := regexp.Compile(p)
		if err != nil {
			log.Printf("忽略无效的网卡排除正则 %q: %v", p, err)
			continue
		}
		c.netExclude = append(c.netExclude, re)
	}
	c.net.exclude = c.netExclude
	c.net.static = &c.netdetail
	if len(cfg.Net.STUNServers) > 0 {
		c.natProber = &natProber{servers: cfg.Net.STUNServers, detail: &c.netdetail}
		c.natState.Store(model.NATInfo{Enabled: true, Type: "unknown"})
	} else {
		c.natState.Store(model.NATInfo{Enabled: false, Type: "disabled"})
	}
	c.diskio.prev = map[string]diskCounter{}
	c.alerts = alert.New(cfg.Alerts.Rules, cfg.Alerts.Webhook, cfg.Alerts.History)
	c.snap.Store(model.Snapshot{Disks: []model.Disk{}, CPU: model.CPU{Cores: []float64{}}})
	c.procs.Store(procSnapshot{Items: []model.Proc{}})
	c.services.Store(model.ServiceList{Items: []model.Service{}})
	c.alertState.Store(model.AlertState{Rules: []model.AlertRuleStatus{}, Events: []model.AlertEvent{}})
	c.healthRep.Store(model.HealthReport{Grade: "unknown", GradeText: "评估中", Checks: []model.HealthCheck{}})
	c.statEvents.Store(make(chan struct{}))
	c.procEvents.Store(make(chan struct{}))
	c.serviceEvents.Store(make(chan struct{}))
	c.alertEvents.Store(make(chan struct{}))
	return c
}

// Start 先同步采一轮（保证首屏可用），再启动周期采样协程。
func (c *Collector) Start(ctx context.Context) {
	c.SampleOnce()
	if c.natProber != nil {
		go c.natProber.run(ctx, func(info model.NATInfo) { c.natState.Store(info) })
	}
	go c.loop(ctx)
}

func (c *Collector) loop(ctx context.Context) {
	statTick := time.NewTicker(time.Duration(c.cfg.Interval) * time.Second)
	procTick := time.NewTicker(time.Duration(c.cfg.ProcInterval) * time.Second)
	diskTick := time.NewTicker(time.Duration(c.cfg.DiskInterval) * time.Second)
	defer statTick.Stop()
	defer procTick.Stop()
	defer diskTick.Stop()

	var serviceTick <-chan time.Time
	if len(c.cfg.Services) > 0 {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		serviceTick = t.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-statTick.C:
			c.sampleStat()
		case <-procTick.C:
			c.sampleProcs()
		case <-diskTick.C:
			c.sampleDisks()
		case <-serviceTick:
			c.sampleServices()
		}
	}
}

// SampleOnce 同步执行一轮完整采样，供 --once 与首屏使用。
// 先采磁盘再采基础指标，保证首次发布的快照就包含挂载点。
func (c *Collector) SampleOnce() {
	c.sampleDisks()
	c.sampleStat()
	c.sampleProcs()
	c.sampleServices()
}

func (c *Collector) sampleStat() {
	now := time.Now()
	cpu, err := c.cpu.sample()
	if err != nil {
		log.Printf("CPU 采集失败: %v", err)
	}
	mem, total := c.sampleMem()
	c.memTotal = total
	netv := c.net.sample(now)
	netv.NAT = c.natInfo()
	load, tasks := readLoad()

	snap := model.Snapshot{
		Ts:       now.Unix(),
		Interval: c.cfg.Interval,
		Host:     c.host,
		CPU:      cpu,
		Mem:      mem,
		Disks:    c.disks,
		Net:      netv,
		Load:     load,
		Tasks:    tasks,
		Uptime:   readUptime(),
	}
	if snap.Disks == nil {
		snap.Disks = []model.Disk{}
	}
	if snap.CPU.Cores == nil {
		snap.CPU.Cores = []float64{}
	}
	prev := c.prevStat
	c.snap.Store(snap)
	c.prevStat = snap
	c.healthRep.Store(health.Evaluate(snap, c.Services().Items, c.currentProcs(), prev))
	c.appendTrend(snap)
	c.alerts.Evaluate(snap)
	if c.prober != nil {
		c.alerts.EvaluateProbes(c.prober.Results())
	}
	c.alertState.Store(c.alerts.State())
	notifyEvent(&c.statEvents)
	notifyEvent(&c.alertEvents)
}

// appendTrend 保留最近 1 小时的数据点，按采样间隔自动推算容量。
func (c *Collector) appendTrend(s model.Snapshot) {
	p := model.TrendPoint{
		Ts:   s.Ts,
		CPU:  s.CPU.Pct,
		Mem:  s.Mem.Pct,
		Load: s.Load[0],
		Rx:   s.Net.RxRate,
		Tx:   s.Net.TxRate,
	}
	capacity := 3600 / c.cfg.Interval
	if capacity < 60 {
		capacity = 60
	}

	c.trendMu.Lock()
	c.trend = append(c.trend, p)
	if len(c.trend) > capacity {
		c.trend = c.trend[len(c.trend)-capacity:]
	}
	c.trendMu.Unlock()
}

// History 返回最近 minutes 分钟的趋势点，minutes 限制在 1–60。
func (c *Collector) History(minutes int) model.Trend {
	if minutes <= 0 {
		minutes = 60
	}
	if minutes > 60 {
		minutes = 60
	}
	cutoff := time.Now().Unix() - int64(minutes)*60

	c.trendMu.Lock()
	defer c.trendMu.Unlock()
	points := make([]model.TrendPoint, 0, len(c.trend))
	for _, p := range c.trend {
		if p.Ts >= cutoff {
			points = append(points, p)
		}
	}
	return model.Trend{Interval: c.cfg.Interval, Points: points}
}

// AttachProber 注入拨测数据源，使 probe 规则能参与告警评估。
func (c *Collector) AttachProber(p Prober) {
	c.prober = p
}

// Probes 返回拨测结果快照。
func (c *Collector) Probes() model.ProbeList {
	if c.prober == nil {
		return model.ProbeList{Items: []model.ProbeResult{}}
	}
	v := c.prober.Results()
	if v.Items == nil {
		v.Items = []model.ProbeResult{}
	}
	return v
}

// Alerts 返回告警中心快照。
func (c *Collector) Alerts() model.AlertState {
	v, _ := c.alertState.Load().(model.AlertState)
	if v.Rules == nil {
		v.Rules = []model.AlertRuleStatus{}
	}
	if v.Events == nil {
		v.Events = []model.AlertEvent{}
	}
	return v
}

// AlertUpdates 返回告警状态更新通道；每次采样后旧通道关闭并替换。
func (c *Collector) AlertUpdates() <-chan struct{} {
	return c.alertEvents.Load().(chan struct{})
}

// Net 返回网络页快照：监听端口、连接状态与网卡/路由/DNS 等详情。
// 监听表有 5 秒缓存，慢变信息有 15 秒缓存，速率取自最近一次采样。
func (c *Collector) Net() model.NetInfo {
	info := c.netscan.Scan()

	cur := c.net.Last()
	ifaces := make([]model.NetIf, 0, len(cur.Ifaces))
	for _, v := range cur.Ifaces {
		ifaces = append(ifaces, v)
	}
	sort.Slice(ifaces, func(i, j int) bool {
		if ifaces[i].Excluded != ifaces[j].Excluded {
			return !ifaces[i].Excluded
		}
		return ifaces[i].Name < ifaces[j].Name
	})
	info.Interfaces = ifaces
	info.PublicIPs = cur.PublicIPs
	if info.PublicIPs == nil {
		info.PublicIPs = []model.PublicIP{}
	}
	info.NAT = c.natInfo()

	routes, dns, arp, sock, conn := c.netdetail.snapshot()
	info.Routes = routes
	info.DNS = dns
	info.ARP = arp
	info.SockStat = sock
	info.Conntrack = conn
	return info
}

// natInfo 返回最近一次 STUN 探测结果。
func (c *Collector) natInfo() model.NATInfo {
	v, _ := c.natState.Load().(model.NATInfo)
	return v
}

// StatUpdates 返回基础指标更新通道；每次采样后旧通道关闭并替换。
func (c *Collector) StatUpdates() <-chan struct{} {
	return c.statEvents.Load().(chan struct{})
}

// ProcUpdates 返回进程列表更新通道；每次采样后旧通道关闭并替换。
func (c *Collector) ProcUpdates() <-chan struct{} {
	return c.procEvents.Load().(chan struct{})
}

func notifyEvent(v *atomic.Value) {
	ch := v.Swap(make(chan struct{})).(chan struct{})
	close(ch)
}

// Snapshot 返回最新快照副本。
func (c *Collector) Snapshot() model.Snapshot {
	v, _ := c.snap.Load().(model.Snapshot)
	if v.Disks == nil {
		v.Disks = []model.Disk{}
	}
	if v.CPU.Cores == nil {
		v.CPU.Cores = []float64{}
	}
	return v
}

// Ready 表示快照已生成且未过期（用于 /healthz 与 API 预热判断）。
func (c *Collector) Ready() bool {
	s := c.Snapshot()
	if s.Ts == 0 {
		return false
	}
	return time.Since(time.Unix(s.Ts, 0)) < time.Duration(3*c.cfg.Interval)*time.Second
}

// Health 返回最近一次健康评估结果。
func (c *Collector) Health() model.HealthReport {
	v, _ := c.healthRep.Load().(model.HealthReport)
	if v.Checks == nil {
		v.Checks = []model.HealthCheck{}
	}
	return v
}

// KillProc 终止指定进程，由 HTTP 层在鉴权、CSRF 与开关校验通过后调用。
func (c *Collector) KillProc(pid int, action model.KillAction) error {
	return killProcess(pid, action)
}
