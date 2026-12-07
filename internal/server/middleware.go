// HTTP 中间件：panic 恢复、安全响应头（含 CSP）、请求方法白名单、鉴权拦截
// 与客户端 IP 解析。
//
// authGuard 按 IP 统计认证失败次数，滑动窗口内超限（默认 1 分钟 10 次）返回 429，
// 用于抵御口令暴力破解。
package server

import (
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type failState struct {
	count int
	first time.Time
}

// authGuard 按 IP 统计认证失败次数，滑动窗口内超限后返回 429。
type authGuard struct {
	mu     sync.Mutex
	fails  map[string]*failState
	max    int
	window time.Duration
}

func newAuthGuard() *authGuard {
	return &authGuard{fails: make(map[string]*failState), max: 10, window: time.Minute}
}

func (a *authGuard) blocked(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, ok := a.fails[ip]
	if !ok {
		return false
	}
	if time.Since(f.first) > a.window {
		delete(a.fails, ip)
		return false
	}
	return f.count >= a.max
}

func (a *authGuard) fail(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.fails) > 2048 {
		for k, v := range a.fails {
			if time.Since(v.first) > a.window {
				delete(a.fails, k)
			}
		}
	}
	f, ok := a.fails[ip]
	if !ok || time.Since(f.first) > a.window {
		a.fails[ip] = &failState{count: 1, first: time.Now()}
		return
	}
	f.count++
}

func (a *authGuard) reset(ip string) {
	a.mu.Lock()
	delete(a.fails, ip)
	a.mu.Unlock()
}

func (s *Server) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("panic: %v (%s %s)", v, r.Method, r.URL.Path)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withMethod(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		case http.MethodPost:
			// 登录/登出为表单提交，Docker、EasyTier 与文件的写操作为 API 调用，均在处理器内校验来源。
			if r.URL.Path != "/login" && r.URL.Path != "/logout" &&
				!strings.HasPrefix(r.URL.Path, "/api/docker/") &&
				!strings.HasPrefix(r.URL.Path, "/api/easytier/") &&
				!strings.HasPrefix(r.URL.Path, "/api/files/") &&
				r.URL.Path != "/api/proc/kill" {
				methodNotAllowed(w, "GET, HEAD")
				return
			}
		case http.MethodDelete:
			if !strings.HasPrefix(r.URL.Path, "/api/docker/") {
				methodNotAllowed(w, "GET, HEAD")
				return
			}
		default:
			methodNotAllowed(w, "GET, HEAD")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.cfg.AuthEnabled() || s.publicPath(r) {
			next.ServeHTTP(w, r)
			return
		}
		if s.authenticated(r) {
			next.ServeHTTP(w, r)
			return
		}
		// 未登录访问页面时跳转登录页；接口与 WebSocket 直接返回 401。
		if wantsHTML(r) {
			target := "/login?next=" + url.QueryEscape(r.URL.RequestURI())
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	})
}

// clientIP 默认取 TCP 对端地址；仅在显式信任反代时采信 X-Forwarded-For 首项。
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if ip := net.ParseIP(first); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
