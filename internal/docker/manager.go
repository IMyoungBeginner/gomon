package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxLogBytes 限制返回给前端的日志体积，超出时保留末尾。
const maxLogBytes = 64 << 10

// ErrProjectEmpty 表示 Compose 项目下没有可操作的容器。
var ErrProjectEmpty = errors.New("项目下没有容器")

// Container 是精简后的容器信息，作为前端 JSON 契约。
// Project/Service 来自 Docker Compose 标签，非 Compose 容器为空。
type Container struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Image   string            `json:"image"`
	Command string            `json:"command"`
	State   string            `json:"state"`
	Status  string            `json:"status"`
	Created int64             `json:"created"`
	Project string            `json:"project"`
	Service string            `json:"service"`
	Labels  map[string]string `json:"labels,omitempty"`
	Ports   []Port            `json:"ports"`
}

// Port 描述一个端口映射；PublicPort 为 0 表示仅声明未发布。
type Port struct {
	IP          string `json:"ip"`
	PrivatePort uint16 `json:"private_port"`
	PublicPort  uint16 `json:"public_port"`
	Type        string `json:"type"`
}

// Stats 是单容器的一次资源快照。
type Stats struct {
	CPU      float64 `json:"cpu"`
	MemUsed  uint64  `json:"mem_used"`
	MemLimit uint64  `json:"mem_limit"`
	MemPct   float64 `json:"mem_pct"`
	NetRx    uint64  `json:"net_rx"`
	NetTx    uint64  `json:"net_tx"`
	Pids     uint64  `json:"pids"`
}

// Manager 封装容器列表、启停、日志与统计能力。
type Manager struct {
	cli *Client
}

// NewManager 创建指向指定 socket 的管理器。
func NewManager(socket string) *Manager {
	return &Manager{cli: NewClient(socket)}
}

// List 返回全部容器（含已停止）。
func (m *Manager) List(ctx context.Context) ([]Container, error) {
	body, err := m.cli.do(ctx, http.MethodGet, "/containers/json?all=1")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID      string            `json:"Id"`
		Names   []string          `json:"Names"`
		Image   string            `json:"Image"`
		Command string            `json:"Command"`
		Created int64             `json:"Created"`
		State   string            `json:"State"`
		Status  string            `json:"Status"`
		Labels  map[string]string `json:"Labels"`
		Ports   []struct {
			IP          string `json:"IP"`
			PrivatePort uint16 `json:"PrivatePort"`
			PublicPort  uint16 `json:"PublicPort"`
			Type        string `json:"Type"`
		} `json:"Ports"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析容器列表失败: %w", err)
	}

	out := make([]Container, 0, len(raw))
	for _, c := range raw {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		ct := Container{
			ID:      c.ID,
			Name:    name,
			Image:   c.Image,
			Command: c.Command,
			State:   normalizeState(c.State),
			Status:  c.Status,
			Created: c.Created,
			Project: c.Labels["com.docker.compose.project"],
			Service: c.Labels["com.docker.compose.service"],
			Labels:  c.Labels,
			Ports:   make([]Port, 0, len(c.Ports)),
		}
		for _, p := range c.Ports {
			ct.Ports = append(ct.Ports, Port{
				IP:          p.IP,
				PrivatePort: p.PrivatePort,
				PublicPort:  p.PublicPort,
				Type:        p.Type,
			})
		}
		out = append(out, ct)
	}
	return out, nil
}

func normalizeState(s string) string {
	switch s {
	case "running", "exited", "paused", "created", "restarting", "removing", "dead":
		return s
	case "":
		return "unknown"
	default:
		return "unknown"
	}
}

// validActions 限定可执行的操作，避免任意路径拼接。
var validActions = map[string]bool{"start": true, "stop": true, "restart": true}

// Action 执行启动/停止/重启；304 表示已处于目标状态，视为成功。
func (m *Manager) Action(ctx context.Context, id, action string) error {
	if !validActions[action] {
		return fmt.Errorf("不支持的操作: %s", action)
	}
	_, err := m.cli.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/"+action)
	if err == nil {
		return nil
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotModified {
		return nil
	}
	return err
}

// ProjectAction 对 Compose 项目下的全部容器执行启动/停止/重启。
// 并发上限为 4，返回成功的容器数；部分失败时返回首个错误。
func (m *Manager) ProjectAction(ctx context.Context, project, action string) (int, error) {
	if project == "" {
		return 0, fmt.Errorf("%w: 项目名为空", ErrProjectEmpty)
	}
	if !validActions[action] {
		return 0, fmt.Errorf("不支持的操作: %s", action)
	}
	items, err := m.List(ctx)
	if err != nil {
		return 0, err
	}
	targets := make([]string, 0, len(items))
	for _, c := range items {
		if c.Project == project {
			targets = append(targets, c.ID)
		}
	}
	if len(targets) == 0 {
		return 0, fmt.Errorf("%w: %s", ErrProjectEmpty, project)
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		done     int
	)
	sem := make(chan struct{}, 4)
	for _, id := range targets {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := m.Action(ctx, id, action); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			done++
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return done, firstErr
}

// Logs 返回容器末尾 tail 行日志（stdout+stderr）。
func (m *Manager) Logs(ctx context.Context, id string, tail int) (string, error) {
	if tail < 1 {
		tail = 200
	}
	if tail > 2000 {
		tail = 2000
	}
	q := url.Values{}
	q.Set("stdout", "1")
	q.Set("stderr", "1")
	q.Set("timestamps", "0")
	q.Set("tail", strconv.Itoa(tail))

	body, err := m.cli.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs?"+q.Encode())
	if err != nil {
		return "", err
	}
	text := strings.TrimRight(decodeLogs(body), "\n")
	if strings.TrimSpace(text) == "" {
		return "（暂无日志输出）", nil
	}
	return text, nil
}

// decodeLogs 解开 Docker 的 8 字节多路复用帧；非分帧（TTY）内容原样返回。
func decodeLogs(b []byte) string {
	s := string(b)
	// 首帧：流类型 0–2 且长度大于 0，才认为是分帧格式。
	if len(b) >= 8 && b[0] <= 2 && binary.BigEndian.Uint32(b[4:8]) > 0 {
		var sb strings.Builder
		sb.Grow(len(b))
		for i := 0; i+8 <= len(b); {
			if b[i] > 2 {
				return string(b)
			}
			size := int(binary.BigEndian.Uint32(b[i+4 : i+8]))
			start := i + 8
			if size > len(b)-start {
				sb.Write(b[start:])
				break
			}
			sb.Write(b[start : start+size])
			i = start + size
		}
		s = sb.String()
	}
	if len(s) > maxLogBytes {
		s = s[len(s)-maxLogBytes:]
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
	}
	return s
}

// cpuStats 对应 Docker 返回的 cpu_stats / precpu_stats。
type cpuStats struct {
	CPUUsage struct {
		TotalUsage  uint64   `json:"total_usage"`
		PercpuUsage []uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	SystemCPUUsage uint64 `json:"system_cpu_usage"`
	OnlineCPUs     uint32 `json:"online_cpus"`
}

type statsRaw struct {
	CPUStats    cpuStats `json:"cpu_stats"`
	PreCPUStats cpuStats `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64 `json:"usage"`
		Limit uint64 `json:"limit"`
		Stats struct {
			Cache        uint64 `json:"cache"`
			InactiveFile uint64 `json:"inactive_file"`
		} `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	PidsStats struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
}

// Stats 读取一次容器资源快照。一次采样若缺少 CPU 基线，会再取一次以算出使用率。
func (m *Manager) Stats(ctx context.Context, id string) (Stats, error) {
	path := "/containers/" + url.PathEscape(id) + "/stats?stream=false&one-shot=true"
	cur, err := m.fetchStats(ctx, path)
	if err != nil {
		return Stats{}, err
	}

	cpu, ok := cpuPercent(cur.CPUStats, cur.PreCPUStats)
	if !ok {
		timer := time.NewTimer(600 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Stats{}, ctx.Err()
		case <-timer.C:
		}
		next, err := m.fetchStats(ctx, path)
		if err != nil {
			return Stats{}, err
		}
		cpu, _ = cpuPercent(next.CPUStats, cur.CPUStats)
		cur = next
	}

	memUsed := cur.MemoryStats.Usage
	cache := cur.MemoryStats.Stats.Cache
	if cache == 0 {
		cache = cur.MemoryStats.Stats.InactiveFile
	}
	if cache < memUsed {
		memUsed -= cache
	} else {
		memUsed = 0
	}
	var memPct float64
	if cur.MemoryStats.Limit > 0 {
		memPct = float64(memUsed) / float64(cur.MemoryStats.Limit) * 100
	}

	var rx, tx uint64
	for _, n := range cur.Networks {
		rx += n.RxBytes
		tx += n.TxBytes
	}

	return Stats{
		CPU:      cpu,
		MemUsed:  memUsed,
		MemLimit: cur.MemoryStats.Limit,
		MemPct:   memPct,
		NetRx:    rx,
		NetTx:    tx,
		Pids:     cur.PidsStats.Current,
	}, nil
}

func (m *Manager) fetchStats(ctx context.Context, path string) (statsRaw, error) {
	var r statsRaw
	body, err := m.cli.do(ctx, http.MethodGet, path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("解析容器统计失败: %w", err)
	}
	return r, nil
}

// cpuPercent 按 Docker 官方公式计算：Δcpu/Δsystem × 在线核数 × 100。
func cpuPercent(cur, pre cpuStats) (float64, bool) {
	cpuDelta := float64(cur.CPUUsage.TotalUsage) - float64(pre.CPUUsage.TotalUsage)
	sysDelta := float64(cur.SystemCPUUsage) - float64(pre.SystemCPUUsage)
	if cpuDelta < 0 || sysDelta <= 0 {
		return 0, false
	}
	cpus := cur.OnlineCPUs
	if cpus == 0 {
		cpus = uint32(len(cur.CPUUsage.PercpuUsage))
	}
	if cpus == 0 {
		cpus = 1
	}
	return cpuDelta / sysDelta * float64(cpus) * 100, true
}

// containerNamePattern 与 Docker 容器名规则一致，禁止路径分隔符等字符。
var containerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// PortBinding 描述宿主机到容器的端口映射；HostIP 为空表示监听全部地址。
type PortBinding struct {
	HostIP        string
	HostPort      int
	ContainerPort int
	Proto         string
}

// CreateSpec 描述创建容器的参数，仅由服务端按内置目录构造。
type CreateSpec struct {
	Name    string
	Image   string
	Env     []string
	Labels  map[string]string
	Binds   []string
	Ports   []PortBinding
	Restart string
	// CapAdd 申请额外的 Linux capabilities（如 NET_ADMIN），仅目录内固定使用。
	CapAdd []string
	// Devices 需要映射进容器的宿主机设备路径（如 /dev/net/tun）。
	Devices []string
}

type hostPort struct {
	HostIP   string `json:"HostIp,omitempty"`
	HostPort string `json:"HostPort"`
}

type deviceMapping struct {
	PathOnHost        string `json:"PathOnHost"`
	PathInContainer   string `json:"PathInContainer"`
	CgroupPermissions string `json:"CgroupPermissions"`
}

type createHostConfig struct {
	Binds         []string              `json:"Binds,omitempty"`
	PortBindings  map[string][]hostPort `json:"PortBindings,omitempty"`
	CapAdd        []string              `json:"CapAdd,omitempty"`
	Devices       []deviceMapping       `json:"Devices,omitempty"`
	RestartPolicy struct {
		Name string `json:"Name"`
	} `json:"RestartPolicy"`
}

type createBody struct {
	Image        string              `json:"Image"`
	Env          []string            `json:"Env,omitempty"`
	Labels       map[string]string   `json:"Labels,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	HostConfig   createHostConfig    `json:"HostConfig"`
}

// CreateContainer 创建容器并返回容器 ID；同名容器已存在时返回 409。
func (m *Manager) CreateContainer(ctx context.Context, spec CreateSpec) (string, error) {
	if !containerNamePattern.MatchString(spec.Name) {
		return "", fmt.Errorf("无效的容器名: %q", spec.Name)
	}
	if spec.Image == "" {
		return "", errors.New("镜像不能为空")
	}
	body := createBody{
		Image:  spec.Image,
		Env:    spec.Env,
		Labels: spec.Labels,
	}
	body.HostConfig.Binds = spec.Binds
	body.HostConfig.RestartPolicy.Name = spec.Restart
	body.HostConfig.CapAdd = spec.CapAdd
	for _, dev := range spec.Devices {
		dev = strings.TrimSpace(dev)
		if !strings.HasPrefix(dev, "/dev/") || strings.Contains(dev, "..") {
			return "", fmt.Errorf("无效的设备路径: %q", dev)
		}
		body.HostConfig.Devices = append(body.HostConfig.Devices, deviceMapping{
			PathOnHost:        dev,
			PathInContainer:   dev,
			CgroupPermissions: "rwm",
		})
	}
	for _, p := range spec.Ports {
		proto := p.Proto
		if proto == "" {
			proto = "tcp"
		}
		key := strconv.Itoa(p.ContainerPort) + "/" + proto
		if body.ExposedPorts == nil {
			body.ExposedPorts = map[string]struct{}{}
		}
		body.ExposedPorts[key] = struct{}{}
		if body.HostConfig.PortBindings == nil {
			body.HostConfig.PortBindings = map[string][]hostPort{}
		}
		body.HostConfig.PortBindings[key] = append(body.HostConfig.PortBindings[key], hostPort{
			HostIP:   p.HostIP,
			HostPort: strconv.Itoa(p.HostPort),
		})
	}

	raw, err := m.cli.doJSON(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(spec.Name), body)
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("解析创建结果失败: %w", err)
	}
	if out.ID == "" {
		return "", errors.New("Docker 未返回容器 ID")
	}
	return out.ID, nil
}

// RemoveContainer 强制删除容器，数据卷默认保留；容器不存在时视为成功。
func (m *Manager) RemoveContainer(ctx context.Context, name string) error {
	if !containerNamePattern.MatchString(name) {
		return fmt.Errorf("无效的容器名: %q", name)
	}
	q := url.Values{}
	q.Set("force", "1")
	q.Set("v", "0")
	_, err := m.cli.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(name)+"?"+q.Encode())
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return nil
		}
	}
	return err
}

// pullLine 是镜像拉取进度流中的一行 JSON。
type pullLine struct {
	Status   string `json:"status"`
	Progress string `json:"progress"`
	ID       string `json:"id"`
	Error    string `json:"error"`
}

// pullMessage 解析一行拉取进度；返回可读文本与流内错误消息。
func pullMessage(line []byte) (string, string) {
	if len(bytes.TrimSpace(line)) == 0 {
		return "", ""
	}
	var p pullLine
	if json.Unmarshal(line, &p) != nil {
		return "", ""
	}
	msg := strings.TrimSpace(p.Status)
	if p.Progress != "" {
		msg += " " + p.Progress
	}
	if p.ID != "" && msg != "" {
		msg = p.ID + " " + msg
	}
	return msg, p.Error
}

// PullImage 拉取镜像，progress 会收到逐行进度文本；流内错误转为返回值。
func (m *Manager) PullImage(ctx context.Context, ref string, progress func(string)) error {
	repo, tag, err := splitImageRef(ref)
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("fromImage", repo)
	q.Set("tag", tag)

	var streamErr string
	err = m.cli.stream(ctx, http.MethodPost, "/images/create?"+q.Encode(), func(line []byte) {
		msg, e := pullMessage(line)
		if e != "" {
			streamErr = e
			return
		}
		if msg != "" && progress != nil {
			progress(msg)
		}
	})
	if err != nil {
		return err
	}
	if streamErr != "" {
		return errors.New(streamErr)
	}
	return nil
}

// splitImageRef 拆分 仓库:标签，仓库可含 registry 与端口；不支持 digest。
func splitImageRef(ref string) (string, string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.ContainsAny(ref, " \t\n@") {
		return "", "", fmt.Errorf("无效的镜像引用: %q", ref)
	}
	repo, tag := ref, "latest"
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		repo, tag = ref[:i], ref[i+1:]
	}
	if repo == "" || tag == "" {
		return "", "", fmt.Errorf("无效的镜像引用: %q", ref)
	}
	return repo, tag, nil
}
