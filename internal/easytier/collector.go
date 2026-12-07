// 本文件实现 EasyTier 组网状态的采集器。
//
// 背景：面板每次刷新会并发请求 node / peers / routes / stats / connectors
// 等多个接口，若每个接口都现场 fork 一个 easytier-cli 进程，一方面会因并发
// fork 触发写时复制内存翻倍、在 cgroup 的 MemoryMax 上限下被内核杀掉，
// 另一方面在 CPUQuota 限制下每次调用耗时可达 1~2 秒，容易撞上接口超时。
//
// 因此改为与 collect 包一致的模式：后台单 goroutine 周期采集，
// 结果整体写入 atomic.Value，HTTP 层只做无锁读取，实现「单写多读」。
package easytier

import (
	"context"
	"errors"
	"log"
	"sync/atomic"
	"time"
)

// Snapshot 是一轮采集得到的组网状态快照。
//
// 各字段独立记录错误：某个子命令失败时只清空对应字段，
// 不影响其它字段继续展示，便于页面局部降级而不是整页空白。
type Snapshot struct {
	// Node 为本机节点信息。
	Node Node
	// Peers 为组网对端列表。
	Peers []Peer
	// Routes 为路由表。
	Routes []Route
	// Traffic 为累计流量统计。
	Traffic Traffic
	// Connectors 为连接器列表。
	Connectors []Connector
	// NodeErr 为节点信息采集失败时的错误描述。
	NodeErr string
	// PeersErr 为组网对端采集失败时的错误描述。
	PeersErr string
	// RoutesErr 为路由表采集失败时的错误描述。
	RoutesErr string
	// StatsErr 为流量统计采集失败时的错误描述。
	StatsErr string
	// ConnectorsErr 为连接器采集失败时的错误描述。
	ConnectorsErr string
	// Install 为 EasyTier 本体的安装状态。
	Install Status
	// InstallErr 为安装状态采集失败时的错误描述。
	InstallErr string
	// InstallAt 为安装状态最近一次采集时间（Unix 秒）。
	InstallAt int64
	// At 为本轮采集完成时间（Unix 秒）。
	At int64
}

// installStatusInterval 为安装状态的采集周期。
//
// 安装状态几乎不变，但每次采集都要 fork easytier-core 与 systemctl 两个外部命令，
// 代价远高于组网状态查询，因此单独降频，避免每次刷新都现场 fork。
const installStatusInterval = 60 * time.Second

// StatusProvider 提供 EasyTier 本体的安装状态，由 Installer 实现。
type StatusProvider interface {
	// Status 查询安装状态。
	Status(ctx context.Context) Status
}

// Collector 周期采集 EasyTier 状态，HTTP 层从快照读取。
type Collector struct {
	// mgr 为 CLI 调用入口。
	mgr *Manager
	// inst 为安装状态提供者，为 nil 时不采集安装状态。
	inst StatusProvider
	// interval 为组网状态采集周期。
	interval time.Duration
	// installInterval 为安装状态采集周期。
	installInterval time.Duration
	// snap 保存最近一轮快照。
	snap atomic.Value // Snapshot
}

// NewCollector 创建采集器。interval 小于等于 0 时取默认值 10 秒。
//
// inst 为 nil 时不采集安装状态，接口层对应的安装状态字段为空。
func NewCollector(mgr *Manager, interval time.Duration, inst StatusProvider) *Collector {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	c := &Collector{mgr: mgr, inst: inst, interval: interval, installInterval: installStatusInterval}
	c.snap.Store(Snapshot{Peers: []Peer{}, Routes: []Route{}, Connectors: []Connector{}})
	return c
}

// Start 先同步采一轮（保证首屏可用），再启动周期采集协程。
func (c *Collector) Start(ctx context.Context) {
	c.SampleOnce(ctx)
	go c.loop(ctx)
}

// loop 按固定周期采集。
func (c *Collector) loop(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.SampleOnce(ctx)
		}
	}
}

// SampleOnce 采集一轮并写入快照。
//
// 采集失败时保留上一轮的数据，只更新错误描述，
// 这样 CLI 短暂不可用不会让页面内容整体清空。
func (c *Collector) SampleOnce(ctx context.Context) {
	// 先取出上一轮快照，安装状态未到刷新周期时沿用旧值。
	prev := c.Snapshot()
	now := time.Now().Unix()
	snap := Snapshot{
		Peers:      []Peer{},
		Routes:     []Route{},
		Connectors: []Connector{},
		Install:    prev.Install,
		InstallErr: prev.InstallErr,
		InstallAt:  prev.InstallAt,
		At:         now,
	}

	var errs []string
	// 各子命令独立容错，任一失败只记录错误并继续采集其它项。
	note := func(what string, err error) string {
		if err == nil {
			return ""
		}
		msg := what + ": " + err.Error()
		errs = append(errs, msg)
		return msg
	}

	node, err := c.mgr.Node(ctx)
	if err != nil {
		snap.NodeErr = note("节点信息", err)
	} else {
		snap.Node = node
	}

	peers, err := c.mgr.Peers(ctx)
	if err != nil {
		snap.PeersErr = note("组网对端", err)
	} else {
		snap.Peers = peers
	}

	routes, err := c.mgr.Routes(ctx)
	if err != nil {
		snap.RoutesErr = note("路由表", err)
	} else {
		snap.Routes = routes
	}

	traffic, err := c.mgr.Stats(ctx)
	if err != nil {
		snap.StatsErr = note("流量统计", err)
	} else {
		snap.Traffic = traffic
	}

	conns, err := c.mgr.Connectors(ctx)
	if err != nil {
		snap.ConnectorsErr = note("连接器", err)
	} else {
		snap.Connectors = conns
	}

	// 安装状态单独降频采集：每次都要 fork 两个外部命令，
	// 而安装信息几乎不变，没必要跟着组网状态一起高频刷新。
	if c.inst != nil && (snap.InstallAt == 0 || now-snap.InstallAt >= int64(c.installInterval/time.Second)) {
		snap.Install = c.inst.Status(ctx)
		snap.InstallAt = now
		snap.InstallErr = ""
		if ctx.Err() != nil {
			snap.InstallErr = "采集安装状态失败: " + ctx.Err().Error()
		}
	}

	if len(errs) > 0 {
		log.Printf("EasyTier 采集部分失败: %s", joinErrors(errs))
	}

	c.snap.Store(snap)
}

// Snapshot 返回最近一轮快照。
func (c *Collector) Snapshot() Snapshot {
	s, _ := c.snap.Load().(Snapshot)
	return s
}

// joinErrors 合并多条错误信息。
func joinErrors(errs []string) string {
	out := ""
	for i, e := range errs {
		if i > 0 {
			out += "；"
		}
		out += e
	}
	return out
}

// Source 是把采集器适配成 server 层数据源的薄封装。
//
// 只读接口全部从快照读取，不触发任何进程调用；
// 连接器增删仍需现场调用 CLI，因为写操作必须立即生效。
type Source struct {
	// col 为底层采集器。
	col *Collector
	// mgr 用于执行连接器写操作。
	mgr *Manager
}

// NewSource 创建数据源适配器。
func NewSource(col *Collector, mgr *Manager) *Source {
	return &Source{col: col, mgr: mgr}
}

// Node 返回最近一轮采集的本机节点信息。
func (s *Source) Node(context.Context) (Node, error) {
	snap := s.col.Snapshot()
	if snap.NodeErr != "" {
		return Node{}, errors.New(snap.NodeErr)
	}
	return snap.Node, nil
}

// Peers 返回最近一轮采集的组网对端列表。
func (s *Source) Peers(context.Context) ([]Peer, error) {
	snap := s.col.Snapshot()
	if snap.PeersErr != "" {
		return nil, errors.New(snap.PeersErr)
	}
	return snap.Peers, nil
}

// Routes 返回最近一轮采集的路由表。
func (s *Source) Routes(context.Context) ([]Route, error) {
	snap := s.col.Snapshot()
	if snap.RoutesErr != "" {
		return nil, errors.New(snap.RoutesErr)
	}
	return snap.Routes, nil
}

// Stats 返回最近一轮采集的流量统计。
func (s *Source) Stats(context.Context) (Traffic, error) {
	snap := s.col.Snapshot()
	if snap.StatsErr != "" {
		return Traffic{}, errors.New(snap.StatsErr)
	}
	return snap.Traffic, nil
}

// Connectors 返回最近一轮采集的连接器列表。
func (s *Source) Connectors(context.Context) ([]Connector, error) {
	snap := s.col.Snapshot()
	if snap.ConnectorsErr != "" {
		return nil, errors.New(snap.ConnectorsErr)
	}
	return snap.Connectors, nil
}

// InstallStatus 返回最近一轮采集的 EasyTier 安装状态。
//
// 安装状态由后台采集器降频刷新，接口层只读快照，不再现场 fork 外部命令。
func (s *Source) InstallStatus(context.Context) (Status, error) {
	snap := s.col.Snapshot()
	if snap.InstallErr != "" {
		return Status{}, errors.New(snap.InstallErr)
	}
	return snap.Install, nil
}

// Config 返回脱敏后的 EasyTier 配置文件内容。
func (s *Source) Config(context.Context) (ConfigContent, error) {
	return ReadConfig()
}

// SaveConfig 保存 EasyTier 配置文件。
func (s *Source) SaveConfig(ctx context.Context, content, secret string) error {
	return SaveConfig(content, secret)
}

// AddConnector 添加一个连接器，写操作立即生效。
func (s *Source) AddConnector(ctx context.Context, url string) error {
	return s.mgr.AddConnector(ctx, url)
}

// RemoveConnector 移除一个连接器，写操作立即生效。
func (s *Source) RemoveConnector(ctx context.Context, url string) error {
	return s.mgr.RemoveConnector(ctx, url)
}

// Available 报告 CLI 是否可用，供导航栏决定是否显示组网入口。
func (s *Source) Available() bool {
	return s.mgr.Available()
}

// Err 返回最近一轮采集的整体错误描述，供页面提示用。
func (s *Source) Err() string {
	snap := s.col.Snapshot()
	return joinErrors([]string{snap.NodeErr, snap.PeersErr, snap.RoutesErr, snap.StatsErr, snap.ConnectorsErr})
}
