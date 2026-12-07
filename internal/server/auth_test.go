// 认证相关测试：页面渲染、会话登录流程、Basic Auth 回退与 meta 接口暴露的开关。
//
// 本文件同时提供 server 包测试共用的桩件（stubSource / testConfig / newTestServer）。
package server

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gomon/internal/config"
	"gomon/internal/model"
)

type stubSource struct{}

func (stubSource) Snapshot() model.Snapshot       { return model.Snapshot{Ts: time.Now().Unix()} }
func (stubSource) Procs(string, int) []model.Proc { return nil }
func (stubSource) Net() model.NetInfo             { return model.NetInfo{} }
func (stubSource) Services() model.ServiceList    { return model.ServiceList{} }
func (stubSource) Alerts() model.AlertState       { return model.AlertState{} }
func (stubSource) History(int) model.Trend        { return model.Trend{} }
func (stubSource) Probes() model.ProbeList        { return model.ProbeList{} }
func (stubSource) Health() model.HealthReport {
	return model.HealthReport{Ready: true, Checks: []model.HealthCheck{}}
}
func (stubSource) ProcDetail(int) (model.ProcDetail, error) { return model.ProcDetail{}, nil }
func (stubSource) KillProc(int, model.KillAction) error     { return nil }
func (stubSource) Ready() bool                              { return true }

func testConfig(auth bool) *config.Config {
	cfg := &config.Config{
		Host:       "127.0.0.1",
		Port:       8080,
		User:       "admin",
		SessionTTL: 720,
	}
	if auth {
		cfg.Salt = "salt"
		cfg.PasswordHash = config.HashPassword(cfg.Salt, "secret")
	}
	return cfg
}

func newTestServer(t *testing.T, cfg *config.Config) *httptest.Server {
	t.Helper()
	srv, err := New(cfg, stubSource{}, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	t.Cleanup(ts.Close)
	return ts
}

func noRedirectClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestPagesRenderWithLayout(t *testing.T) {
	ts := newTestServer(t, testConfig(false))
	cli := noRedirectClient()

	for _, path := range []string{"/", "/trend", "/alerts", "/probes", "/network", "/logs", "/docker", "/easytier"} {
		resp, err := cli.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, resp.StatusCode)
		}
		if !strings.Contains(string(body), `class="nav"`) {
			t.Fatalf("GET %s 未包含统一导航", path)
		}
		if strings.Contains(string(body), `action="/logout"`) {
			t.Fatalf("GET %s 在未启用认证时仍显示退出按钮", path)
		}
	}
}

func TestAuthFlow(t *testing.T) {
	ts := newTestServer(t, testConfig(true))
	cli := noRedirectClient()

	resp, err := cli.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("未登录访问首页 = %d %q, want 303 /login", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, err = cli.Get(ts.URL + "/api/stat")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录访问 API = %d, want 401", resp.StatusCode)
	}

	resp, err = cli.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", resp.StatusCode)
	}

	// 跨站来源的登录提交必须被拒绝。
	form := url.Values{"user": {"admin"}, "password": {"secret"}}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨站 Origin 登录 = %d, want 403", resp.StatusCode)
	}

	// 部分浏览器不发送 Origin/Referer，仅带 Sec-Fetch-Site: same-origin，也应放行。
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err = cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("Sec-Fetch-Site 同源登录 = %d %q, want 303 /", resp.StatusCode, resp.Header.Get("Location"))
	}

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	resp, err = cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("登录 = %d %q, want 303 /", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, err = cli.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `action="/logout"`) {
		t.Fatalf("登录后访问首页 = %d, 未看到退出按钮", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/logout", nil)
	req.Header.Set("Origin", ts.URL)
	resp, err = cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("登出 = %d %q, want 303 /login", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, err = cli.Get(ts.URL + "/api/stat")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("登出后访问 API = %d, want 401", resp.StatusCode)
	}
}

func TestBasicAuthFallback(t *testing.T) {
	ts := newTestServer(t, testConfig(true))
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/stat", nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Basic Auth 访问 API = %d, want 200", resp.StatusCode)
	}
}

func TestMetaDestructiveFlag(t *testing.T) {
	cfg := testConfig(false)
	ts := newTestServer(t, cfg)

	resp, err := noRedirectClient().Get(ts.URL + "/api/meta")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"destructive":false`) {
		t.Fatalf("meta destructive 默认应为 false: %s", body)
	}

	cfg.AllowDestructive = true
	resp, err = noRedirectClient().Get(ts.URL + "/api/meta")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"destructive":true`) {
		t.Fatalf("meta destructive 应为 true: %s", body)
	}
}
