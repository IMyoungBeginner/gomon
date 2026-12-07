// Package server 提供 HTTP 服务、安全中间件与 API 路由。
//
// 分层约定：本包只依赖 Source / DockerSource 接口与 model，不直接依赖 collect，
// 因此单元测试可用假数据源替换真实采集器。
//
// 文件划分：
//   - server.go：Server 结构、路由注册、模板与静态资源加载、监听（含端口占用自动回退）
//   - middleware.go：panic 恢复、安全响应头、方法白名单、鉴权、客户端 IP 解析
//   - auth.go：会话 Cookie + Basic Auth 登录、失败限流、同源校验
//   - handlers.go：页面与只读 API 处理函数
//   - docker.go / files.go / logs.go / proc.go / export.go / websocket.go：各业务域接口
package server

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"gomon/internal/config"
	"gomon/internal/docker"
	"gomon/internal/easytier"
	"gomon/internal/model"
	"gomon/web"
)

// Source 是 HTTP 层依赖的数据源接口，便于用假数据做单元测试。
type Source interface {
	Snapshot() model.Snapshot
	Procs(sortBy string, limit int) []model.Proc
	Net() model.NetInfo
	Services() model.ServiceList
	Alerts() model.AlertState
	History(minutes int) model.Trend
	Probes() model.ProbeList
	Health() model.HealthReport
	ProcDetail(pid int) (model.ProcDetail, error)
	KillProc(pid int, action model.KillAction) error
	Ready() bool
}

// DockerSource 是 Docker 页面依赖的接口，便于替换实现。
type DockerSource interface {
	List(ctx context.Context) ([]docker.Container, error)
	Action(ctx context.Context, id, action string) error
	ProjectAction(ctx context.Context, project, action string) (int, error)
	Logs(ctx context.Context, id string, tail int) (string, error)
	Stats(ctx context.Context, id string) (docker.Stats, error)
	// ComposeAvailable 报告本机是否可用 docker compose 命令。
	ComposeAvailable(ctx context.Context) bool
	// ComposeDeploy 按给定 compose 内容或文件部署项目，返回命令输出。
	ComposeDeploy(ctx context.Context, spec docker.ComposeSpec) (string, error)
	// RemoveProject 移除 Compose 项目下的容器与网络，返回被移除的容器数。
	RemoveProject(ctx context.Context, project string) (int, error)
}

// EasyTierSource 是 EasyTier 页面依赖的接口，便于替换实现。
type EasyTierSource interface {
	Node(ctx context.Context) (easytier.Node, error)
	Peers(ctx context.Context) ([]easytier.Peer, error)
	Routes(ctx context.Context) ([]easytier.Route, error)
	Stats(ctx context.Context) (easytier.Traffic, error)
	Connectors(ctx context.Context) ([]easytier.Connector, error)
	InstallStatus(ctx context.Context) (easytier.Status, error)
	Config(ctx context.Context) (easytier.ConfigContent, error)
	SaveConfig(ctx context.Context, content, secret string) error
	AddConnector(ctx context.Context, url string) error
	RemoveConnector(ctx context.Context, url string) error
}

type asset struct {
	contentType string
	data        []byte
}

// pageSpec 描述一个页面在统一布局中的标题、页脚与脚本。
type pageSpec struct {
	file   string
	title  string
	footer string
	script string
}

var pageSpecs = map[string]pageSpec{
	"index":    {"index.html", "gomon · 服务器监控", "gomon · 轻量 Linux 监控面板 · 数据仅存于本机内存", "/app.js"},
	"trend":    {"trend.html", "gomon · 历史趋势", "gomon · 轻量 Linux 监控面板 · 历史数据只保留最近 1 小时，存于内存", "/trend.js"},
	"alerts":   {"alerts.html", "gomon · 告警中心", "gomon · 轻量 Linux 监控面板 · 告警规则只读，来自配置文件", "/alerts.js"},
	"probes":   {"probes.html", "gomon · 拨测监控", "gomon · 轻量 Linux 监控面板 · 拨测目标来自配置文件 probes.targets", "/probes.js"},
	"network":  {"network.html", "gomon · 端口与连接", "gomon · 轻量 Linux 监控面板 · 数据来自 /proc/net", "/network.js"},
	"easytier": {"easytier.html", "gomon · EasyTier 组网", "gomon · 轻量 Linux 监控面板 · 仅展示本机 EasyTier 组网状态", "/easytier.js"},
	"logs":     {"logs.html", "gomon · 日志查看", "gomon · 轻量 Linux 监控面板 · 仅可读取配置文件 logs.files 白名单中的文件", "/logs.js"},
	"docker":   {"docker.html", "gomon · Docker 容器", "gomon · 轻量 Linux 监控面板 · 仅操作本机 Docker 容器", "/docker.js"},
	"files":    {"files.html", "gomon · 文件管理", "gomon · 轻量 Linux 监控面板 · 仅能访问配置 files.root 指定的目录", "/files.js"},
}

// Server 持有配置、数据源、模板与预加载的静态资源。
type Server struct {
	cfg       *config.Config
	src       Source
	docker    DockerSource
	easytier  EasyTierSource
	auth      *authGuard
	sessions  *sessionStore
	pages     map[string]*template.Template
	login     *template.Template
	assets    map[string]asset
	filesRoot string
	handler   http.Handler
	// boundAddr 记录实际监听的地址，端口冲突自动回退后可能与配置不同。
	boundAddr string
}

// New 加载内嵌前端资源与模板，构建处理器链。
// et 为 EasyTier 模块，传入 nil 时不启用（页面与接口返回 503）。
func New(cfg *config.Config, src Source, dk DockerSource, et EasyTierSource) (*Server, error) {
	s := &Server{
		cfg: cfg, src: src, docker: dk, easytier: et,
		pages:  map[string]*template.Template{},
		assets: map[string]asset{},
	}

	for name, spec := range pageSpecs {
		t, err := template.New(name).ParseFS(web.FS, "layout.html", spec.file)
		if err != nil {
			return nil, fmt.Errorf("解析页面模板 %s 失败: %w", spec.file, err)
		}
		s.pages[name] = t
	}

	login, err := template.New("login").ParseFS(web.FS, "login.html")
	if err != nil {
		return nil, fmt.Errorf("解析登录页模板失败: %w", err)
	}
	s.login = login

	for _, name := range []string{"app.js", "docker.js", "easytier.js", "network.js", "alerts.js", "trend.js", "probes.js", "logs.js", "files.js", "realtime.js", "login.js", "style.css"} {
		data, err := web.FS.ReadFile(name)
		if err != nil {
			return nil, err
		}
		ct := "text/javascript; charset=utf-8"
		if name == "style.css" {
			ct = "text/css; charset=utf-8"
		}
		s.assets["/"+name] = asset{contentType: ct, data: data}
	}

	s.sessions = newSessionStore(time.Duration(cfg.SessionTTL) * time.Minute)
	if cfg.Files.Root != "" {
		s.filesRoot = cfg.Files.Root
		// 根目录本身若为软链，解析后作为后续校验基准，避免误判越界。
		if real, err := filepath.EvalSymlinks(cfg.Files.Root); err == nil {
			s.filesRoot = real
		}
	}
	if cfg.AuthEnabled() {
		s.auth = newAuthGuard()
	}
	s.handler = s.buildHandler()
	return s, nil
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/docker", s.handleDockerPage)
	mux.HandleFunc("/easytier", s.handleEasyTierPage)
	mux.HandleFunc("/files", s.handleFilesPage)
	mux.HandleFunc("/network", s.handleNetworkPage)
	mux.HandleFunc("/alerts", s.handleAlertPage)
	mux.HandleFunc("/trend", s.handleTrendPage)
	mux.HandleFunc("/probes", s.handleProbePage)
	mux.HandleFunc("/logs", s.handleLogPage)
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/api/stat", s.handleStat)
	mux.HandleFunc("/api/health", s.handleHealthReport)
	mux.HandleFunc("/api/procs", s.handleProcs)
	mux.HandleFunc("/api/proc", s.handleProcDetail)
	mux.HandleFunc("/api/proc/kill", s.handleProcKill)
	mux.HandleFunc("/api/net", s.handleNet)
	mux.HandleFunc("/api/services", s.handleServices)
	mux.HandleFunc("/api/alerts", s.handleAlerts)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/probes", s.handleProbes)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/export", s.handleExport)
	mux.HandleFunc("/api/meta", s.handleMeta)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/api/docker/", s.handleDockerAPI)
	mux.HandleFunc("/api/docker/compose/", s.handleDockerCompose)
	mux.HandleFunc("/api/easytier/", s.handleEasyTierAPI)
	mux.HandleFunc("/api/files", s.handleFilesAPI)
	mux.HandleFunc("/api/files/", s.handleFilesAPI)
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/ws", s.handleWebSocket)
	for p := range s.assets {
		path := p
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			s.serveAsset(w, r, path)
		})
	}

	var h http.Handler = mux
	h = s.withAuth(h)
	h = s.withMethod(h)
	h = s.withSecurity(h)
	h = s.withRecover(h)
	return h
}

// Run 显式绑定端口，冲突时立即返回错误；上下文取消后优雅关闭。
// portFallbackRange 是端口被占用时向后查找空闲端口的最大尝试次数。
const portFallbackRange = 20

// listen 尝试在配置端口上监听；若端口已被占用，则向后逐个尝试空闲端口，
// 避免因端口冲突导致服务无法启动。返回实际监听的地址。
func (s *Server) listen() (net.Listener, error) {
	addr := s.cfg.ListenAddr()
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	if !isAddrInUse(err) {
		return nil, fmt.Errorf("无法监听 %s: %w", addr, err)
	}

	// 端口冲突：向后寻找可用端口。
	host, portStr, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, fmt.Errorf("无法监听 %s: %w（可用 --port 指定其他端口）", addr, err)
	}
	port, convErr := strconv.Atoi(portStr)
	if convErr != nil {
		return nil, fmt.Errorf("无法解析端口 %s: %w", portStr, convErr)
	}
	for i := 1; i <= portFallbackRange; i++ {
		candidate := net.JoinHostPort(host, strconv.Itoa(port+i))
		ln, candErr := net.Listen("tcp", candidate)
		if candErr == nil {
			log.Printf("端口 %d 已被占用，自动改用 %s", port, candidate)
			return ln, nil
		}
		if !isAddrInUse(candErr) {
			return nil, fmt.Errorf("无法监听 %s: %w", candidate, candErr)
		}
	}
	return nil, fmt.Errorf("端口 %d 已被占用，且向后 %d 个端口均不可用（可用 --port 指定其他端口）", port, portFallbackRange)
}

// isAddrInUse 判断错误是否为「地址已被占用」。
func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}

// Listen 预先绑定监听地址并返回实际地址。
// 端口冲突时会被自动改用空闲端口，因此实际地址可能与配置不同。
// 调用方可用它先拿到最终地址再启动服务。
func (s *Server) Listen() (net.Listener, string, error) {
	ln, err := s.listen()
	if err != nil {
		return nil, "", err
	}
	s.boundAddr = ln.Addr().String()
	return ln, s.boundAddr, nil
}

// BoundAddr 返回实际监听地址；未监听时返回配置中的地址。
func (s *Server) BoundAddr() string {
	if s.boundAddr != "" {
		return s.boundAddr
	}
	return s.cfg.ListenAddr()
}

// Serve 在已绑定的监听器上启动 HTTP 服务并阻塞直到 ctx 取消。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	// 文件上传/下载可能持续很久，因此不设置整体读写超时；
	// 仍用 ReadHeaderTimeout 防御慢速头部攻击，用 IdleTimeout 回收空闲连接。
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Run 启动 HTTP 服务并阻塞直到 ctx 取消。
func (s *Server) Run(ctx context.Context) error {
	ln, err := s.listen()
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}
