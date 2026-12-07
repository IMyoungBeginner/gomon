// EasyTier 接口层：/api/easytier/ 下的节点状态、对端、路由、流量与连接器管理。
//
// 安全约束：节点配置中的 network_secret 等敏感字段在 easytier 包内即被丢弃，
// 不会下发前端；连接器写操作必须通过 csrfOK，且 URL 需通过白名单校验。
package server

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gomon/internal/config"
	"gomon/internal/easytier"
)

// connectorPattern 校验连接器 URL：仅允许 easytier 支持的协议与 host:port 形式，
// 禁止携带路径、查询参数或凭据，防止非法地址被写入组网配置。
var connectorPattern = regexp.MustCompile(`^(tcp|udp|ws|wss|quic|tls|kcp|wg)://[A-Za-z0-9.\-]+(:[0-9]{1,5})?$`)

// easytierAvailable 报告 EasyTier 模块是否可用，用于控制导航入口显示。
// 未安装 easytier-cli 时隐藏入口，避免点击后报「未安装」。
func (s *Server) easytierAvailable() bool {
	if s.easytier == nil {
		return false
	}
	switch p := s.easytier.(type) {
	case *easytier.Source:
		return p.Available()
	}
	return true
}

// handleEasyTierAPI 处理 /api/easytier/ 下的请求。
func (s *Server) handleEasyTierAPI(w http.ResponseWriter, r *http.Request) {
	if s.easytier == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "EasyTier 功能未启用"})
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/easytier/"), "/")
	switch rest {
	case "node", "peers", "routes", "stats", "connectors", "access", "install-status":
		if !allowRead(w, r) {
			return
		}
		s.handleEasyTierRead(w, r, rest)
	case "config":
		// 读取是只读操作，保存则会改动系统状态，两条路径校验不同。
		if r.Method == http.MethodPost {
			s.handleEasyTierWrite(w, r, rest)
			return
		}
		if !allowRead(w, r) {
			return
		}
		s.handleEasyTierConfig(w, r)
	case "connectors/add", "connectors/remove":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if !csrfOK(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
			return
		}
		s.handleEasyTierConnector(w, r, strings.HasSuffix(rest, "/remove"))
	case "install", "uninstall", "expose":
		s.handleEasyTierWrite(w, r, rest)
	default:
		http.NotFound(w, r)
	}
}

// handleEasyTierWrite 处理安装、卸载与组网暴露开关这三类写操作。
//
// 这三项都会改动系统状态（写入文件、启停服务、调用官方安装脚本），
// 因此统一要求：POST、csrfOK 同源校验、且开启 allow_destructive 开关。
func (s *Server) handleEasyTierWrite(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "该操作会改动系统状态，需要以 --allow-destructive 启动 gomon",
		})
		return
	}

	switch action {
	case "install":
		s.handleEasyTierInstall(w, r)
	case "uninstall":
		s.handleEasyTierUninstall(w, r)
	case "expose":
		s.handleEasyTierExpose(w, r)
	case "config":
		s.handleEasyTierSaveConfig(w, r)
	}
}

// handleEasyTierConfig 返回脱敏后的 EasyTier 配置文件。
//
// network_secret 的值以占位符返回，真实密钥不会出现在响应里。
func (s *Server) handleEasyTierConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.easytier.Config(r.Context())
	if err != nil {
		s.writeEasyTierError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// handleEasyTierSaveConfig 保存 EasyTier 配置文件。
//
// 请求体为 JSON：{"content": "配置文本", "secret": "新的组网密钥（留空表示不修改）"}。
// 保存流程：合并密钥 → easytier-core 校验语法 → 备份原文件 → 原子落盘 → 重启组网服务。
func (s *Server) handleEasyTierSaveConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// Content 为配置文本。
		Content string `json:"content"`
		// Secret 为新的组网密钥，留空表示保持原值。
		Secret string `json:"secret"`
	}
	if !decodeSmallJSON(w, r, &body) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.easytier.SaveConfig(ctx, body.Content, body.Secret); err != nil {
		s.writeEasyTierError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"result": "ok",
		"action": "config",
		"hint":   "配置已保存，正在重启组网服务，组网会短暂断开…",
	})
	// 延迟重启：让浏览器先收到响应。
	// 重启期间组网会短暂断开，若面板正是经组网访问，连接会闪断一下。
	go restartEasyTier(s.cfg)
}

// restartEasyTier 延迟重启组网服务，让新配置生效。
//
// 重启后 easytier 可能重新分配虚拟 IP（配置里启用 dhcp 时）。
// 组网暴露模式下面板绑在旧 IP 上会直接失联，
// 因此这里比对虚拟 IP，不一致时把面板也重启一次，让它重新绑定。
func restartEasyTier(cfg *config.Config) {
	// 等待响应写回并让浏览器收到结果。
	time.Sleep(2 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := easytier.RestartService(ctx); err != nil {
		log.Printf("重启组网服务失败: %v", err)
		return
	}
	if !cfg.EasyTier.Expose {
		return
	}

	// 等组网重新握手完成再取虚拟 IP。
	time.Sleep(3 * time.Second)
	mgr := easytier.New(cfg.EasyTier.CLI, cfg.EasyTier.RPCPortal)
	ip, err := mgr.VirtualIP(ctx)
	if err != nil {
		log.Printf("重启组网服务后未取到虚拟 IP: %v", err)
		return
	}
	if ip == cfg.Host {
		return
	}
	log.Printf("组网虚拟 IP 已变为 %s（面板原绑定 %s），重启面板以重新绑定", ip, cfg.Host)
	restartSelf()
}

// handleEasyTierRead 处理各只读查询接口。
func (s *Server) handleEasyTierRead(w http.ResponseWriter, r *http.Request, what string) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	switch what {
	case "node":
		node, err := s.easytier.Node(ctx)
		if err != nil {
			s.writeEasyTierError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, node)
	case "peers":
		peers, err := s.easytier.Peers(ctx)
		if err != nil {
			s.writeEasyTierError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ts":    time.Now().Unix(),
			"count": len(peers),
			"items": peers,
		})
	case "routes":
		routes, err := s.easytier.Routes(ctx)
		if err != nil {
			s.writeEasyTierError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ts":    time.Now().Unix(),
			"count": len(routes),
			"items": routes,
		})
	case "stats":
		traffic, err := s.easytier.Stats(ctx)
		if err != nil {
			s.writeEasyTierError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, traffic)
	case "connectors":
		list, err := s.easytier.Connectors(ctx)
		if err != nil {
			s.writeEasyTierError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ts":    time.Now().Unix(),
			"count": len(list),
			"items": list,
		})
	case "access":
		s.handleEasyTierAccess(w, r)
	case "install-status":
		s.handleEasyTierInstallStatus(w, r)
	}
}

// easytierInstaller 返回 EasyTier 安装器，按配置里的代理地址创建。
func (s *Server) easytierInstaller() *easytier.Installer {
	return easytier.NewInstaller(s.cfg.EasyTier.GHProxy)
}

// restartSelf 重启 gomon 自身，使配置改动生效。
//
// 通过 systemd-run 延迟几秒执行 systemctl restart，避免当前进程被立刻终止
// 导致响应无法送达浏览器。若不在 systemd 环境下则无法自动重启，直接返回。
func restartSelf() {
	go func() {
		// 等待响应写回并让浏览器收到结果。
		time.Sleep(2 * time.Second)

		unit := ""
		if b, err := os.ReadFile("/proc/self/cgroup"); err == nil {
			// cgroup 形如 0::/system.slice/gomon.service
			if i := strings.LastIndex(string(b), "/system.slice/"); i >= 0 {
				rest := strings.TrimSpace(string(b)[i+len("/system.slice/"):])
				rest = strings.TrimSuffix(rest, "\n")
				if strings.HasSuffix(rest, ".service") {
					unit = rest
				}
			}
		}
		if unit == "" {
			// 非 systemd 部署：无法自行重启，交给用户手动处理。
			return
		}

		cmd := exec.Command("systemd-run", "--on-active=2s", "--unit=gomon-restart-"+strconv.Itoa(os.Getpid()),
			"--description=gomon restart after config change", "systemctl", "restart", unit)
		cmd.Stdout = nil
		cmd.Stderr = nil
		_ = cmd.Run()
	}()
}

// handleEasyTierInstallStatus 返回 EasyTier 本体的安装状态。
//
// 状态由后台采集器降频刷新，这里只读快照，
// 避免每次请求都现场 fork easytier-core 与 systemctl 而长时间阻塞。
func (s *Server) handleEasyTierInstallStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.easytier.InstallStatus(r.Context())
	if err != nil {
		s.writeEasyTierError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleEasyTierInstall 调用官方脚本安装 EasyTier。
//
// 安装过程需要 root 权限并会下载二进制，耗时较长，因此不设短超时。
func (s *Server) handleEasyTierInstall(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()

	inst := s.easytierInstaller()
	if err := inst.Install(ctx); err != nil {
		s.writeEasyTierError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"result": "ok",
		"action": "install",
		"status": inst.Status(ctx),
	})
}

// handleEasyTierUninstall 调用官方脚本卸载 EasyTier。
func (s *Server) handleEasyTierUninstall(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()

	inst := s.easytierInstaller()
	if err := inst.Uninstall(ctx); err != nil {
		s.writeEasyTierError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"result": "ok",
		"action": "uninstall",
		"status": inst.Status(ctx),
	})
}

// handleEasyTierExpose 切换「仅监听虚拟 IP」的组网暴露开关。
//
// 改动配置后需重启服务才能生效，因此这里在落盘后重启自身，
// 让用户立刻拿到新的访问地址。
func (s *Server) handleEasyTierExpose(w http.ResponseWriter, r *http.Request) {
	want := r.URL.Query().Get("enabled") != "0"

	// 开启前先确认能取到虚拟 IP，否则改绑后面板会失去可访问地址。
	if want {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if _, err := s.easytier.Node(ctx); err != nil {
			s.writeEasyTierError(w, err)
			return
		}
	}

	if err := s.cfg.SetEasyTierExpose(want); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	// 重启会中断本次响应，先把结果写回再触发重启。
	writeJSON(w, http.StatusOK, map[string]any{
		"result": "ok",
		"action": "expose",
		"expose": want,
		"hint":   "配置已保存，正在重启 gomon 使其生效…",
	})
	restartSelf()
}

// easyTierAccess 描述面板当前的暴露状态与经组网的访问方式。
type easyTierAccess struct {
	// ListenAddr 为实际监听地址。
	ListenAddr string `json:"listen_addr"`
	// VirtualIP 为本机 EasyTier 虚拟 IP，未连上组网时为空。
	VirtualIP string `json:"virtual_ip"`
	// MeshURL 为经组网访问面板的地址。
	MeshURL string `json:"mesh_url"`
	// PublicExposed 表示面板仍监听在所有网卡上，可被公网直接访问。
	PublicExposed bool `json:"public_exposed"`
	// ExposeEnabled 表示已启用「仅监听虚拟 IP」模式。
	ExposeEnabled bool `json:"expose_enabled"`
	// AuthEnabled 表示面板开启了密码认证。
	AuthEnabled bool `json:"auth_enabled"`
	// Hint 为改绑建议，为空表示当前无需处理。
	Hint string `json:"hint"`
	// Error 为读取组网状态失败时的原因，成功时为空。
	Error string `json:"error,omitempty"`
}

// handleEasyTierAccess 返回面板的暴露状态与组网访问地址。
func (s *Server) handleEasyTierAccess(w http.ResponseWriter, r *http.Request) {
	addr := s.BoundAddr()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		host, portStr = s.cfg.Host, strconv.Itoa(s.cfg.Port)
	}

	acc := easyTierAccess{
		ListenAddr:    addr,
		PublicExposed: isWildcardHost(host),
		ExposeEnabled: s.cfg.EasyTier.Expose,
		AuthEnabled:   s.cfg.AuthEnabled(),
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	node, nodeErr := s.easytier.Node(ctx)
	if nodeErr == nil {
		acc.VirtualIP = node.VirtualIP
	} else {
		// 采集失败时说明原因，避免页面只显示一个空的虚拟 IP 而无从排查。
		acc.Error = nodeErr.Error()
	}
	if acc.VirtualIP != "" {
		acc.MeshURL = "http://" + net.JoinHostPort(acc.VirtualIP, portStr)
	}

	switch {
	case acc.PublicExposed:
		acc.Hint = "面板当前监听所有网卡（" + host + "），仍可被公网直接访问。" +
			"如只需组网访问，请加 --easytier-expose 仅监听虚拟 IP" +
			virtualIPSuffix(acc.VirtualIP) +
			"，或改用 --host 127.0.0.1 配合反向代理。"
	case acc.VirtualIP == "":
		if acc.Error != "" {
			acc.Hint = "面板已不对外监听，但读取 EasyTier 状态失败：" + acc.Error
		} else {
			acc.Hint = "面板已不对外监听，但尚未取得 EasyTier 虚拟 IP，请确认 easytier-core 正常运行。"
		}
	case acc.ExposeEnabled:
		acc.Hint = "面板仅监听虚拟 IP " + acc.VirtualIP + "，公网无法直接访问，请经组网访问。"
	default:
		acc.Hint = "面板监听 " + host + "，仅组网内可达。建议加上 --easytier-expose 明确只监听虚拟 IP。"
	}

	writeJSON(w, http.StatusOK, acc)
}

// virtualIPSuffix 生成虚拟 IP 的补充说明，未取到时返回空串，
// 避免提示语出现「仅监听虚拟 IP ，」这种悬空文本。
func virtualIPSuffix(ip string) string {
	if ip == "" {
		return ""
	}
	return " " + ip
}

// isWildcardHost 判断监听地址是否绑定所有网卡（公网可直接访问）。
func isWildcardHost(host string) bool {
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		return true
	}
	return false
}

// handleEasyTierConnector 处理连接器的添加与移除。
func (s *Server) handleEasyTierConnector(w http.ResponseWriter, r *http.Request, remove bool) {
	target := strings.TrimSpace(r.URL.Query().Get("url"))
	if target == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少 url 参数"})
		return
	}
	if !validConnectorURL(target) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的连接器地址"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	var err error
	if remove {
		err = s.easytier.RemoveConnector(ctx, target)
	} else {
		err = s.easytier.AddConnector(ctx, target)
	}
	if err != nil {
		s.writeEasyTierError(w, err)
		return
	}
	action := "add"
	if remove {
		action = "remove"
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok", "action": action, "url": target})
}

// validConnectorURL 校验连接器地址：协议与主机格式合法，且端口不越界。
func validConnectorURL(raw string) bool {
	if !connectorPattern.MatchString(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	port := u.Port()
	if port == "" {
		return true
	}
	n := 0
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
		if n > 65535 {
			return false
		}
	}
	return n > 0
}

// writeEasyTierError 将 EasyTier 错误转换为合适的 HTTP 状态码。
func (s *Server) writeEasyTierError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, easytier.ErrNotInstalled):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	case errors.Is(err, easytier.ErrConfigNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, easytier.ErrConfigInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, easytier.ErrRootRequired):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, easytier.ErrAlreadyInstalled):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, easytier.ErrInstallFailed), errors.Is(err, easytier.ErrUninstallFailed):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	case errors.Is(err, easytier.ErrUnavailable):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "EasyTier 响应超时"})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}
