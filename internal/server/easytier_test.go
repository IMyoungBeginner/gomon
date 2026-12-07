// EasyTier 接口层测试：连接器地址校验与接口鉴权。
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gomon/internal/easytier"
)

// stubEasyTier 是 EasyTierSource 的测试桩件。
type stubEasyTier struct {
	virtualIP string
}

func (s stubEasyTier) Node(context.Context) (easytier.Node, error) {
	return easytier.Node{VirtualIP: s.virtualIP}, nil
}
func (stubEasyTier) Peers(context.Context) ([]easytier.Peer, error)   { return nil, nil }
func (stubEasyTier) Routes(context.Context) ([]easytier.Route, error) { return nil, nil }
func (stubEasyTier) Stats(context.Context) (easytier.Traffic, error) {
	return easytier.Traffic{}, nil
}
func (stubEasyTier) Connectors(context.Context) ([]easytier.Connector, error) { return nil, nil }
func (stubEasyTier) InstallStatus(context.Context) (easytier.Status, error) {
	return easytier.Status{Installed: true, InstallPath: "/opt/easytier", CoreVersion: "easytier-core 2.6.4"}, nil
}
func (stubEasyTier) Config(context.Context) (easytier.ConfigContent, error) {
	return easytier.ConfigContent{Path: "/opt/easytier/config/default.conf", Content: "hostname = \"n1\"\n"}, nil
}
func (stubEasyTier) SaveConfig(context.Context, string, string) error { return nil }
func (stubEasyTier) AddConnector(context.Context, string) error       { return nil }
func (stubEasyTier) RemoveConnector(context.Context, string) error {
	return nil
}

func TestValidConnectorURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"tcp://1.2.3.4:11010", true},
		{"udp://1.2.3.4:11010", true},
		{"tcp://example.com", true},
		{"tcp://example.com:11010", true},
		{"ws://example.com:11010", true},
		// 非法：缺协议、带路径、带查询、含凭据、端口越界、协议不支持。
		{"1.2.3.4:11010", false},
		{"tcp://1.2.3.4:11010/path", false},
		{"tcp://1.2.3.4:11010?a=1", false},
		{"tcp://user:pass@1.2.3.4:11010", false},
		{"tcp://1.2.3.4:70000", false},
		{"ftp://1.2.3.4:21", false},
		{"tcp://", false},
		{"", false},
		{"tcp://1.2.3.4:11010 ", false},
	}
	for _, c := range cases {
		t.Run(c.url, func(t *testing.T) {
			if got := validConnectorURL(c.url); got != c.want {
				t.Fatalf("validConnectorURL(%q) = %v, want %v", c.url, got, c.want)
			}
		})
	}
}

// 未启用 EasyTier 时接口应返回 503。
func TestEasyTierAPIUnavailable(t *testing.T) {
	ts := newTestServer(t, testConfig(false))
	resp, err := noRedirectClient().Get(ts.URL + "/api/easytier/node")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d, want 503", resp.StatusCode)
	}
}

// 未安装 easytier-cli 时导航栏不应出现「组网」入口。
func TestEasyTierNavHiddenWhenUnavailable(t *testing.T) {
	ts := newTestServer(t, testConfig(false))
	resp, err := noRedirectClient().Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	if strings.Contains(string(body[:n]), `href="/easytier"`) {
		t.Fatal("未安装 easytier-cli 时不应显示组网入口")
	}
}

// access 接口应返回组网访问地址与公网暴露状态。
func TestEasyTierAccessEndpoint(t *testing.T) {
	cases := []struct {
		name         string
		host         string
		virtualIP    string
		wantExposed  bool
		wantMeshURL  string
		wantListenIn string
	}{
		{
			name:         "监听所有网卡时提示暴露",
			host:         "0.0.0.0",
			virtualIP:    "10.126.126.1",
			wantExposed:  true,
			wantMeshURL:  "http://10.126.126.1:8080",
			wantListenIn: "0.0.0.0:8080",
		},
		{
			name:         "监听虚拟 IP 时不暴露",
			host:         "10.126.126.1",
			virtualIP:    "10.126.126.1",
			wantExposed:  false,
			wantMeshURL:  "http://10.126.126.1:8080",
			wantListenIn: "10.126.126.1:8080",
		},
		{
			name:         "未取得虚拟 IP 时无组网地址",
			host:         "127.0.0.1",
			virtualIP:    "",
			wantExposed:  false,
			wantMeshURL:  "",
			wantListenIn: "127.0.0.1:8080",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := testConfig(false)
			cfg.Host = c.host
			srv, err := New(cfg, stubSource{}, nil, &stubEasyTier{virtualIP: c.virtualIP})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ts := httptest.NewServer(srv.handler)
			defer ts.Close()

			resp, err := noRedirectClient().Get(ts.URL + "/api/easytier/access")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("状态码 = %d, want 200", resp.StatusCode)
			}
			var got easyTierAccess
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatalf("解析响应: %v", err)
			}
			if got.PublicExposed != c.wantExposed {
				t.Fatalf("公网暴露 = %v, want %v", got.PublicExposed, c.wantExposed)
			}
			if got.MeshURL != c.wantMeshURL {
				t.Fatalf("组网地址 = %q, want %q", got.MeshURL, c.wantMeshURL)
			}
			if got.ListenAddr != c.wantListenIn {
				t.Fatalf("监听地址 = %q, want %q", got.ListenAddr, c.wantListenIn)
			}
			if got.Hint == "" {
				t.Fatal("应返回改绑提示")
			}
		})
	}
}

// 安装/卸载/暴露开关属于改动系统状态的操作，未开启 allow_destructive 时必须拒绝。
func TestEasyTierSystemOpsRequireDestructive(t *testing.T) {
	srv, err := New(testConfig(false), stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	for _, path := range []string{"/api/easytier/install", "/api/easytier/uninstall", "/api/easytier/expose?enabled=1"} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, nil)
		req.Header.Set("X-Requested-With", "gomon")
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s 状态码 = %d, want 403", path, resp.StatusCode)
		}
	}
}

// 这三类操作同样必须通过 csrfOK 校验，防止跨站触发。
func TestEasyTierSystemOpsRequireCSRF(t *testing.T) {
	cfg := testConfig(false)
	cfg.AllowDestructive = true
	srv, err := New(cfg, stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	for _, path := range []string{"/api/easytier/install", "/api/easytier/uninstall", "/api/easytier/expose?enabled=1"} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, nil)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s 缺少 CSRF 头时状态码 = %d, want 403", path, resp.StatusCode)
		}
	}
}

// GET 不应触发这些写操作。
func TestEasyTierSystemOpsRejectGET(t *testing.T) {
	cfg := testConfig(false)
	cfg.AllowDestructive = true
	srv, err := New(cfg, stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	for _, path := range []string{"/api/easytier/install", "/api/easytier/uninstall", "/api/easytier/expose?enabled=1"} {
		resp, err := noRedirectClient().Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s 状态码 = %d, want 405", path, resp.StatusCode)
		}
	}
}

// install-status 为只读接口，不受 allow_destructive 影响。
func TestEasyTierInstallStatusReadable(t *testing.T) {
	srv, err := New(testConfig(false), stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	resp, err := noRedirectClient().Get(ts.URL + "/api/easytier/install-status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d, want 200", resp.StatusCode)
	}
	var got easytier.Status
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if got.InstallPath == "" {
		t.Fatal("应返回安装目录")
	}
}

// 连接器写操作必须通过 csrfOK 校验。
func TestEasyTierConnectorRequiresCSRF(t *testing.T) {
	srv, err := New(testConfig(false), stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	// 缺少 X-Requested-With 头，应被拒绝。
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/easytier/connectors/add?url=tcp://1.2.3.4:11010", nil)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 头时状态码 = %d, want 403", resp.StatusCode)
	}

	// 带上合法的 X-Requested-With 后应通过 CSRF 校验。
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/easytier/connectors/add?url=tcp://1.2.3.4:11010", nil)
	req.Header.Set("X-Requested-With", "gomon")
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("通过 CSRF 校验后状态码 = %d, want 200", resp.StatusCode)
	}

	// 非法连接器地址应被拒绝。
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/easytier/connectors/add?url=ftp://1.2.3.4:21", nil)
	req.Header.Set("X-Requested-With", "gomon")
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法连接器地址状态码 = %d, want 400", resp.StatusCode)
	}
}

// 配置读取为只读接口，应返回脱敏后的配置内容。
func TestEasyTierConfigReadable(t *testing.T) {
	srv, err := New(testConfig(false), stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	resp, err := noRedirectClient().Get(ts.URL + "/api/easytier/config")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d, want 200", resp.StatusCode)
	}
	var got easytier.ConfigContent
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if got.Path == "" {
		t.Fatal("应返回配置路径")
	}
}

// 配置保存属于改动系统状态的操作：缺 CSRF 头或未开 allow_destructive 都应拒绝。
func TestEasyTierConfigSaveGuards(t *testing.T) {
	cases := []struct {
		name           string
		destructive    bool
		withCSRFHeader bool
		want           int
	}{
		{"缺 CSRF 头", true, false, http.StatusForbidden},
		{"未开 allow_destructive", false, true, http.StatusForbidden},
		{"校验通过", true, true, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// testConfig(false) 表示关闭认证，写操作才不会被 401 拦下。
			cfg := testConfig(false)
			cfg.AllowDestructive = c.destructive
			srv, err := New(cfg, stubSource{}, nil, &stubEasyTier{})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ts := httptest.NewServer(srv.handler)
			defer ts.Close()

			body := strings.NewReader(`{"content":"hostname = \"n1\"\n","secret":""}`)
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/easytier/config", body)
			req.Header.Set("Content-Type", "application/json")
			if c.withCSRFHeader {
				req.Header.Set("X-Requested-With", "gomon")
			}
			resp, err := noRedirectClient().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != c.want {
				t.Fatalf("状态码 = %d, want %d", resp.StatusCode, c.want)
			}
		})
	}
}

// 请求体不是合法 JSON 时应返回 400。
func TestEasyTierConfigSaveRejectsBadBody(t *testing.T) {
	cfg := testConfig(false)
	cfg.AllowDestructive = true
	srv, err := New(cfg, stubSource{}, nil, &stubEasyTier{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/easytier/config", strings.NewReader("not json"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "gomon")
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("状态码 = %d, want 400", resp.StatusCode)
	}
}
