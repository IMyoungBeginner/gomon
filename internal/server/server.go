// Package server 提供 HTTP 服务、安全中间件与 API 路由。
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
	"time"

	"gomon/internal/config"
	"gomon/internal/docker"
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
	ProcDetail(pid int) (model.ProcDetail, error)
	Ready() bool
}

// DockerSource 是 Docker 页面依赖的接口，便于替换实现。
type DockerSource interface {
	List(ctx context.Context) ([]docker.Container, error)
	Action(ctx context.Context, id, action string) error
	ProjectAction(ctx context.Context, project, action string) (int, error)
	Logs(ctx context.Context, id string, tail int) (string, error)
	Stats(ctx context.Context, id string) (docker.Stats, error)
	PullImage(ctx context.Context, ref string, progress func(string)) error
	CreateContainer(ctx context.Context, spec docker.CreateSpec) (string, error)
	RemoveContainer(ctx context.Context, name string) error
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
	"index":   {"index.html", "gomon · 服务器监控", "gomon · 轻量 Linux 监控面板 · 数据仅存于本机内存", "/app.js"},
	"trend":   {"trend.html", "gomon · 历史趋势", "gomon · 轻量 Linux 监控面板 · 历史数据只保留最近 1 小时，存于内存", "/trend.js"},
	"alerts":  {"alerts.html", "gomon · 告警中心", "gomon · 轻量 Linux 监控面板 · 告警规则只读，来自配置文件", "/alerts.js"},
	"probes":  {"probes.html", "gomon · 拨测监控", "gomon · 轻量 Linux 监控面板 · 拨测目标来自配置文件 probes.targets", "/probes.js"},
	"network": {"network.html", "gomon · 端口与连接", "gomon · 轻量 Linux 监控面板 · 数据来自 /proc/net", "/network.js"},
	"logs":    {"logs.html", "gomon · 日志查看", "gomon · 轻量 Linux 监控面板 · 仅可读取配置文件 logs.files 白名单中的文件", "/logs.js"},
	"docker":  {"docker.html", "gomon · Docker 容器", "gomon · 轻量 Linux 监控面板 · 仅操作本机 Docker 容器", "/docker.js"},
	"apps":    {"apps.html", "gomon · 应用商店", "gomon · 轻量 Linux 监控面板 · 应用以 Docker 容器运行，卸载后数据卷保留", "/apps.js"},
}

// Server 持有配置、数据源、模板与预加载的静态资源。
type Server struct {
	cfg      *config.Config
	src      Source
	docker   DockerSource
	apps     *appJobs
	auth     *authGuard
	sessions *sessionStore
	pages    map[string]*template.Template
	login    *template.Template
	assets   map[string]asset
	handler  http.Handler
}

// New 加载内嵌前端资源与模板，构建处理器链。
func New(cfg *config.Config, src Source, dk DockerSource) (*Server, error) {
	s := &Server{
		cfg: cfg, src: src, docker: dk,
		apps:   newAppJobs(),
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

	for _, name := range []string{"app.js", "apps.js", "docker.js", "network.js", "alerts.js", "trend.js", "probes.js", "logs.js", "realtime.js", "style.css"} {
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
	mux.HandleFunc("/apps", s.handleAppsPage)
	mux.HandleFunc("/network", s.handleNetworkPage)
	mux.HandleFunc("/alerts", s.handleAlertPage)
	mux.HandleFunc("/trend", s.handleTrendPage)
	mux.HandleFunc("/probes", s.handleProbePage)
	mux.HandleFunc("/logs", s.handleLogPage)
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/api/stat", s.handleStat)
	mux.HandleFunc("/api/procs", s.handleProcs)
	mux.HandleFunc("/api/proc", s.handleProcDetail)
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
	mux.HandleFunc("/api/apps/", s.handleAppsAPI)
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
func (s *Server) Run(ctx context.Context) error {
	addr := s.cfg.ListenAddr()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("无法监听 %s: %w（可用 --port 指定其他端口）", addr, err)
	}

	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
