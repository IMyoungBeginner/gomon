// 进程写操作接口：终止指定进程。
//
// 校验顺序固定为「开关 → CSRF → 参数合法性 → 执行」，开关判断必须在参数校验之前，
// 关闭时直接返回 403。终止动作由独立的 proc.allow_kill 控制，默认关闭，
// 且不复用 allow_destructive 开关。
package server

import (
	"net/http"
	"strconv"
	"strings"

	"gomon/internal/collect"
)

// handleProcKill 终止进程。需同时满足：开启 proc.allow_kill、通过 CSRF 校验、
// 携带合法的 PID 与终止方式。请求体或查询参数均可传参。
func (s *Server) handleProcKill(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Proc.AllowKill {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "未开启进程终止功能"})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}

	pid, err := strconv.Atoi(strings.TrimSpace(r.FormValue("pid")))
	if err != nil || pid <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的 pid"})
		return
	}
	action, err := collect.ParseKillAction(r.FormValue("action"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if err := s.src.KillProc(pid, action); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok", "pid": strconv.Itoa(pid), "action": string(action)})
}
