// 认证与登录：会话 Cookie + Basic Auth 双模式。
//
// 会话令牌由加密随机数生成，只保存在本机内存中（进程重启即失效）；
// sameOrigin 校验请求来源同源，用于登录表单等无自定义头的提交场景。
package server

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const sessionCookieName = "gomon_session"

// sessionStore 保存登录会话，令牌随机生成，仅存于本机内存，重启后失效。
type sessionStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	expires map[string]time.Time
}

func newSessionStore(ttl time.Duration) *sessionStore {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &sessionStore{ttl: ttl, expires: make(map[string]time.Time)}
}

func (st *sessionStore) create() (string, time.Time, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	exp := time.Now().Add(st.ttl)

	st.mu.Lock()
	defer st.mu.Unlock()
	st.cleanupLocked(time.Now())
	st.expires[token] = exp
	return token, exp, nil
}

func (st *sessionStore) valid(token string) bool {
	if token == "" {
		return false
	}
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	exp, ok := st.expires[token]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(st.expires, token)
		return false
	}
	return true
}

func (st *sessionStore) remove(token string) {
	if token == "" {
		return
	}
	st.mu.Lock()
	delete(st.expires, token)
	st.mu.Unlock()
}

// cleanupLocked 在会话数量较多时清理过期项，避免长期运行内存增长。
func (st *sessionStore) cleanupLocked(now time.Time) {
	if len(st.expires) < 1024 {
		return
	}
	for k, v := range st.expires {
		if now.After(v) {
			delete(st.expires, k)
		}
	}
}

// authenticated 依次检查会话 Cookie 与 Basic Auth，任一通过即视为已登录。
func (s *Server) authenticated(r *http.Request) bool {
	if !s.cfg.AuthEnabled() {
		return true
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && s.sessions.valid(c.Value) {
		return true
	}
	if user, pass, ok := r.BasicAuth(); ok && s.cfg.Verify(user, pass) {
		return true
	}
	return false
}

// publicPath 返回无需登录即可访问的路径：探活、登录页与内嵌静态资源。
func (s *Server) publicPath(r *http.Request) bool {
	switch r.URL.Path {
	case "/healthz", "/login", "/logout", "/favicon.ico":
		return true
	}
	_, ok := s.assets[r.URL.Path]
	return ok
}

// wantsHTML 判断请求是否期望 HTML 页面，用于未登录时跳转登录页而非返回 401。
func wantsHTML(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := r.URL.Path
	return !strings.HasPrefix(p, "/api/") && p != "/metrics" && p != "/ws"
}

func (s *Server) sessionCookie(r *http.Request, token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.secureCookie(r),
	}
}

func (s *Server) secureCookie(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return s.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// handleLogin 处理登录页的展示与表单提交。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.AuthEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if s.authenticated(r) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.renderLogin(w, http.StatusOK, sanitizeNext(r.URL.Query().Get("next")), "")
	case http.MethodPost:
		s.handleLoginPost(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		s.renderLogin(w, http.StatusBadRequest, "/", "请求格式错误")
		return
	}
	if !sameOrigin(r) {
		log.Printf("登录同源校验失败: host=%q origin=%q referer=%q sec-fetch-site=%q x-forwarded-host=%q",
			r.Host, r.Header.Get("Origin"), r.Header.Get("Referer"),
			r.Header.Get("Sec-Fetch-Site"), r.Header.Get("X-Forwarded-Host"))
		s.renderLogin(w, http.StatusForbidden, "/", "拒绝跨站请求")
		return
	}

	ip := clientIP(r, s.cfg.TrustProxy)
	if s.auth.blocked(ip) {
		w.Header().Set("Retry-After", "60")
		s.renderLogin(w, http.StatusTooManyRequests, "/", "尝试次数过多，请稍后再试")
		return
	}

	next := sanitizeNext(r.FormValue("next"))
	if !s.cfg.Verify(r.FormValue("user"), r.FormValue("password")) {
		s.auth.fail(ip)
		s.renderLogin(w, http.StatusUnauthorized, next, "用户名或密码错误")
		return
	}

	token, exp, err := s.sessions.create()
	if err != nil {
		s.renderLogin(w, http.StatusInternalServerError, next, "会话创建失败")
		return
	}
	s.auth.reset(ip)
	http.SetCookie(w, s.sessionCookie(r, token, int(time.Until(exp).Seconds())))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// handleLogout 销毁当前会话并回到登录页。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "拒绝跨站请求", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		s.sessions.remove(c.Value)
	}
	http.SetCookie(w, s.sessionCookie(r, "", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) renderLogin(w http.ResponseWriter, code int, next, msg string) {
	if s.login == nil {
		http.Error(w, "login page unavailable", http.StatusInternalServerError)
		return
	}
	data := struct {
		Next  string
		Error string
	}{Next: next, Error: msg}

	var buf bytes.Buffer
	if err := s.login.ExecuteTemplate(&buf, "login", data); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", pageCSP)
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// sameOrigin 用于无法携带自定义请求头的表单提交（登录/登出）。
// 优先用浏览器强制写入、脚本无法伪造的 Sec-Fetch-Site；
// 旧浏览器回退到 Origin/Referer，并兼容反向代理改写的 X-Forwarded-Host。
func sameOrigin(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
	case "same-origin", "none":
		return true
	case "same-site", "cross-site":
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	// Origin: null 表示不透明来源（沙箱页面、内嵌 WebView、隐私插件等），
	// 与没有来源信息等价，交由密码校验，不按跨站处理。
	if origin == "" || strings.EqualFold(origin, "null") {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
		h := strings.TrimSpace(strings.Split(fwd, ",")[0])
		if h != "" && strings.EqualFold(u.Host, h) {
			return true
		}
	}
	return false
}

// sanitizeNext 只允许站内相对路径，避免开放重定向。
func sanitizeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.IsAbs() || u.Host != "" {
		return "/"
	}
	if strings.HasPrefix(u.Path, "/login") || strings.HasPrefix(u.Path, "/logout") {
		return "/"
	}
	return next
}
