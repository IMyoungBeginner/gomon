// Docker 接口层：/api/docker/ 下的容器列表、日志、统计与启停。
//
// 安全约束：容器 ID / 名称需通过 containerIDPattern 校验；写操作必须通过 csrfOK。
package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gomon/internal/docker"
)

// containerIDPattern 校验容器 ID / 名称，防止路径穿越与非法字符。
var containerIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// handleDockerAPI 处理 /api/docker/ 下的容器列表、日志、统计与启停。
func (s *Server) handleDockerAPI(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Docker 功能未启用"})
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/docker/"), "/")
	parts := strings.Split(rest, "/")

	// Compose 项目级启停：只操作已存在的项目容器，不解析 compose 文件。
	if len(parts) == 3 && parts[0] == "projects" {
		project := parts[1]
		action := parts[2]
		if !containerIDPattern.MatchString(project) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的项目名"})
			return
		}
		if action != "start" && action != "stop" && action != "restart" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if !csrfOK(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		n, err := s.docker.ProjectAction(ctx, project, action)
		if err != nil {
			if errors.Is(err, docker.ErrProjectEmpty) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			s.writeDockerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"result": "ok", "action": action, "project": project, "count": n,
		})
		return
	}

	if len(parts) == 1 && parts[0] == "containers" {
		if !allowRead(w, r) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		items, err := s.docker.List(ctx)
		if err != nil {
			s.writeDockerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ts":    time.Now().Unix(),
			"count": len(items),
			"items": items,
		})
		return
	}

	if len(parts) != 3 || parts[0] != "containers" {
		http.NotFound(w, r)
		return
	}
	id := parts[1]
	if !containerIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的容器 ID"})
		return
	}

	switch parts[2] {
	case "logs":
		if !allowRead(w, r) {
			return
		}
		tail := 200
		if v := r.URL.Query().Get("tail"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				tail = n
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		text, err := s.docker.Logs(ctx, id, tail)
		if err != nil {
			s.writeDockerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "tail": tail, "text": text})
	case "stats":
		if !allowRead(w, r) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		st, err := s.docker.Stats(ctx, id)
		if err != nil {
			s.writeDockerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "start", "stop", "restart":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if !csrfOK(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if err := s.docker.Action(ctx, id, parts[2]); err != nil {
			s.writeDockerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"result": "ok", "action": parts[2], "id": id})
	default:
		http.NotFound(w, r)
	}
}

// allowRead 仅放行 GET/HEAD，其余返回 405。
func allowRead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	return false
}

// csrfOK 要求自定义请求头（跨站表单无法伪造），并校验 Origin/Referer 同源。
func csrfOK(r *http.Request) bool {
	if r.Header.Get("X-Requested-With") != "gomon" {
		return false
	}
	// 浏览器按页面地址计算 Sec-Fetch-Site，不受反向代理改写 Host 影响。
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Host == "" {
		return true // 相对 Referer，无法判断来源，交由自定义头兜底
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	// 反向代理可能改写 Host，额外参考 X-Forwarded-Host。
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
		h := strings.TrimSpace(strings.Split(fwd, ",")[0])
		if h != "" && strings.EqualFold(u.Host, h) {
			return true
		}
	}
	return false
}

func (s *Server) writeDockerError(w http.ResponseWriter, err error) {
	var ae *docker.APIError
	switch {
	case errors.As(err, &ae):
		code := http.StatusBadGateway
		switch ae.Status {
		case http.StatusNotFound:
			code = http.StatusNotFound
		case http.StatusConflict:
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]string{"error": ae.Message})
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "Docker 响应超时"})
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	}
}
