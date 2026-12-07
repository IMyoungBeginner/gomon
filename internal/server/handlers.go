// 页面与只读 API 处理函数：各页面的模板渲染、静态资源输出，
// 以及快照、进程、网络、健康、告警等只读接口。
//
// 统一约定：所有响应经 writeJSON 输出；错误信息不回显内部路径或敏感内容。
package server

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

	"gomon/internal/model"
)

// pageCSP 是页面专用 CSP：允许同源脚本/样式与接口请求，仍禁止内联与外域。
const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "index")
}

func (s *Server) handleDockerPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/docker" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "docker")
}

func (s *Server) handleEasyTierPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/easytier" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "easytier")
}

func (s *Server) handleNetworkPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/network" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "network")
}

func (s *Server) handleAlertPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/alerts" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "alerts")
}

func (s *Server) handleTrendPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/trend" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "trend")
}

func (s *Server) handleProbePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/probes" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "probes")
}

func (s *Server) handleLogPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/logs" {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, "logs")
}

func (s *Server) handleProbes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.src.Probes())
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	minutes := 60
	if v := r.URL.Query().Get("minutes"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			minutes = n
		}
	}
	if minutes < 1 {
		minutes = 1
	}
	if minutes > 60 {
		minutes = 60
	}
	writeJSON(w, http.StatusOK, s.src.History(minutes))
}

func (s *Server) handleNet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.src.Net())
}

// handleHealthReport 返回健康评估；尚未完成首轮采样时返回 503，前端据此显示“评估中”。
func (s *Server) handleHealthReport(w http.ResponseWriter, r *http.Request) {
	rep := s.src.Health()
	status := http.StatusOK
	if !rep.Ready {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, rep)
}

func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.src.Services())
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.src.Alerts())
}

// renderPage 使用统一布局渲染页面，避免每个 HTML 重复维护页头与导航。
func (s *Server) renderPage(w http.ResponseWriter, name string) {
	t, ok := s.pages[name]
	spec, okSpec := pageSpecs[name]
	if !ok || !okSpec {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	data := struct {
		Active string
		Title  string
		Footer string
		Script string
		Auth   bool
		// EasyTier 控制导航栏「组网」入口的显示，未安装 easytier-cli 时隐藏。
		EasyTier bool
	}{
		Active:   name,
		Title:    spec.title,
		Footer:   spec.footer,
		Script:   spec.script,
		Auth:     s.cfg.AuthEnabled(),
		EasyTier: s.easytierAvailable(),
	}

	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {
		log.Printf("渲染页面 %s 失败: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", pageCSP)
	_, _ = w.Write(buf.Bytes())
}

// handleMeta 返回前端用于隐藏/展示危险操作的能力信息。
func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":       s.cfg.Version,
		"auth":          s.cfg.AuthEnabled(),
		"destructive":   s.cfg.AllowDestructive,
		"docker":        s.docker != nil,
		"easytier":      s.easytier != nil,
		"files":         s.filesRoot != "",
		"trend_minutes": 60,
		"compose_write": s.docker != nil,
		"compose_up":    s.docker != nil && s.cfg.AllowDestructive,
		"proc_kill":     s.cfg.Proc.AllowKill,
	})
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, path string) {
	a, ok := s.assets[path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", a.contentType)
	// 内嵌资源随二进制发布，禁止浏览器沿用旧缓存，避免升级后样式/脚本不一致。
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(a.data)
}

func (s *Server) handleStat(w http.ResponseWriter, r *http.Request) {
	snap := s.src.Snapshot()
	if snap.Ts == 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "warming up"})
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleProcs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	sortBy := q.Get("sort")
	switch sortBy {
	case "cpu", "mem", "pid", "name":
	default:
		sortBy = "cpu"
	}

	limit := s.cfg.ProcLimit
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}

	writeJSON(w, http.StatusOK, model.ProcList{Ts: time.Now().Unix(), Items: s.src.Procs(sortBy, limit)})
}

func (s *Server) handleProcDetail(w http.ResponseWriter, r *http.Request) {
	pid, err := strconv.Atoi(r.URL.Query().Get("pid"))
	if err != nil || pid <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的 pid"})
		return
	}
	d, err := s.src.ProcDetail(pid)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// handleHealth 返回探活结果，不泄露敏感信息。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if !s.src.Ready() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("starting"))
		return
	}
	_, _ = w.Write([]byte("ok"))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}
