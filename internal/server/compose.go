// Compose 接口层：/api/docker/compose/ 下的能力探测、项目部署与项目下线。
//
// 安全约束：
//   - 部署与下线都会改动本机容器状态，因此除 csrfOK 外还必须开启 allow_destructive；
//   - 项目名需通过白名单校验，避免污染其它项目的资源；
//   - 请求体大小受限，避免超大 compose 内容占用面板内存。
package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"gomon/internal/docker"
)

// composeMaxBody 限制 compose 部署请求体大小（与 compose 内容上限一致）。
const composeMaxBody = 1 << 20

// handleDockerCompose 处理 /api/docker/compose/ 下的请求。
func (s *Server) handleDockerCompose(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Docker 功能未启用"})
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/docker/compose/"), "/")
	switch rest {
	case "status":
		if !allowRead(w, r) {
			return
		}
		s.handleComposeStatus(w, r)
	case "deploy":
		s.handleComposeDeploy(w, r)
	case "down":
		s.handleComposeDown(w, r)
	default:
		http.NotFound(w, r)
	}
}

// handleComposeStatus 返回 docker compose CLI 的可用状态，供前端决定是否展示部署入口。
func (s *Server) handleComposeStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{
		"available": s.docker.ComposeAvailable(ctx),
	})
}

// handleComposeDeploy 按提交的 compose 内容或主机文件部署项目。
//
// 校验顺序固定为「开关 → CSRF → 参数合法性 → 执行」。
func (s *Server) handleComposeDeploy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "Compose 部署会创建容器，需要以 --allow-destructive 启动 gomon",
		})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}

	var body struct {
		// Project 为 Compose 项目名。
		Project string `json:"project"`
		// Content 为内联 compose 内容。
		Content string `json:"content"`
		// File 为主机上的 compose 文件绝对路径。
		File string `json:"file"`
		// Dir 为相对路径的基准目录。
		Dir string `json:"dir"`
	}
	if !decodeJSONLimit(w, r, &body, composeMaxBody) {
		return
	}

	spec := docker.ComposeSpec{
		Project: strings.TrimSpace(body.Project),
		Content: body.Content,
		File:    strings.TrimSpace(body.File),
		Dir:     strings.TrimSpace(body.Dir),
	}
	if err := docker.ValidateComposeSpec(spec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	// 部署可能需要拉取镜像，耗时较长，因此不设短超时。
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	out, err := s.docker.ComposeDeploy(ctx, spec)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "output": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"result":  "ok",
		"project": spec.Project,
		"output":  out,
	})
}

// handleComposeDown 下线项目：停止并移除该项目下的容器与网络，数据卷保留。
func (s *Server) handleComposeDown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "Compose 下线会删除容器，需要以 --allow-destructive 启动 gomon",
		})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}

	project := strings.TrimSpace(r.FormValue("project"))
	if project == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少 project 参数"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	n, err := s.docker.RemoveProject(ctx, project)
	if err != nil {
		var ae *docker.APIError
		if errors.As(err, &ae) {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": ae.Message})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"result":  "ok",
		"project": project,
		"count":   n,
	})
}
