// Compose 接口测试：验证部署与下线接口的开关、CSRF、参数校验与执行路径。
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gomon/internal/docker"
)

// stubDocker 是 DockerSource 的桩件，记录 compose 调用以便断言。
type stubDocker struct {
	stubSource
	available   bool
	deploySpec  docker.ComposeSpec
	deployOut   string
	deployErr   error
	removedProj string
	removedN    int
	removeErr   error
}

func (s *stubDocker) List(ctx context.Context) ([]docker.Container, error) { return nil, nil }
func (s *stubDocker) Action(ctx context.Context, id, action string) error  { return nil }
func (s *stubDocker) ProjectAction(ctx context.Context, p, a string) (int, error) {
	return 0, nil
}
func (s *stubDocker) Logs(ctx context.Context, id string, tail int) (string, error) {
	return "", nil
}
func (s *stubDocker) Stats(ctx context.Context, id string) (docker.Stats, error) {
	return docker.Stats{}, nil
}
func (s *stubDocker) ComposeAvailable(ctx context.Context) bool { return s.available }
func (s *stubDocker) ComposeDeploy(ctx context.Context, spec docker.ComposeSpec) (string, error) {
	s.deploySpec = spec
	return s.deployOut, s.deployErr
}
func (s *stubDocker) RemoveProject(ctx context.Context, project string) (int, error) {
	s.removedProj = project
	return s.removedN, s.removeErr
}

// newComposeServer 启动带 Docker 桩件的测试服务。
func newComposeServer(t *testing.T, destructive bool, dk DockerSource) *httptest.Server {
	t.Helper()
	cfg := testConfig(false)
	cfg.AllowDestructive = destructive
	srv, err := New(cfg, stubSource{}, dk, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	t.Cleanup(ts.Close)
	return ts
}

// postJSON 发起带 CSRF 头的 JSON POST 请求。
func postJSON(t *testing.T, ts *httptest.Server, path, body string, withCSRF bool) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if withCSRF {
		req.Header.Set("X-Requested-With", "gomon")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestComposeStatus(t *testing.T) {
	dk := &stubDocker{available: true}
	ts := newComposeServer(t, true, dk)

	resp, err := http.Get(ts.URL + "/api/docker/compose/status")
	if err != nil {
		t.Fatalf("GET status: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", resp.StatusCode)
	}
	var body struct {
		Available bool `json:"available"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if !body.Available {
		t.Fatal("available 应为 true")
	}
}

// 部署与下线都会改动系统状态，未开启 allow_destructive 时必须拒绝。
func TestComposeDeployRequiresDestructive(t *testing.T) {
	dk := &stubDocker{}
	ts := newComposeServer(t, false, dk)

	resp := postJSON(t, ts, "/api/docker/compose/deploy", `{"project":"app","content":"services: {}"}`, true)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("状态码 = %d，期望 403", resp.StatusCode)
	}
	if dk.deploySpec.Project != "" {
		t.Fatal("未开启开关时不应执行部署")
	}
}

// 写操作必须通过 CSRF 校验。
func TestComposeDeployRequiresCSRF(t *testing.T) {
	dk := &stubDocker{}
	ts := newComposeServer(t, true, dk)

	resp := postJSON(t, ts, "/api/docker/compose/deploy", `{"project":"app","content":"services: {}"}`, false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("状态码 = %d，期望 403", resp.StatusCode)
	}
	if dk.deploySpec.Project != "" {
		t.Fatal("缺少 CSRF 头时不应执行部署")
	}
}

// 项目名非法时返回 400，且不执行部署。
func TestComposeDeployInvalidProject(t *testing.T) {
	dk := &stubDocker{}
	ts := newComposeServer(t, true, dk)

	resp := postJSON(t, ts, "/api/docker/compose/deploy", `{"project":"Bad Project","content":"services: {}"}`, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("状态码 = %d，期望 400", resp.StatusCode)
	}
	if dk.deploySpec.Project != "" {
		t.Fatal("参数非法时不应执行部署")
	}
}

func TestComposeDeployOK(t *testing.T) {
	dk := &stubDocker{deployOut: "Container app-web-1 Started"}
	ts := newComposeServer(t, true, dk)

	resp := postJSON(t, ts, "/api/docker/compose/deploy", `{"project":"app","content":"services: {}"}`, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", resp.StatusCode)
	}
	if dk.deploySpec.Project != "app" || dk.deploySpec.Content == "" {
		t.Fatalf("部署参数未透传: %+v", dk.deploySpec)
	}
	var body struct {
		Output string `json:"output"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if body.Output != "Container app-web-1 Started" {
		t.Fatalf("输出 = %q", body.Output)
	}
}

// 下线接口同样受开关与 CSRF 约束。
func TestComposeDownGuards(t *testing.T) {
	cases := []struct {
		name        string
		destructive bool
		csrf        bool
		want        int
	}{
		{"未开启开关", false, true, http.StatusForbidden},
		{"缺少 CSRF", true, false, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dk := &stubDocker{}
			ts := newComposeServer(t, c.destructive, dk)
			resp := postJSON(t, ts, "/api/docker/compose/down?project=app", "", c.csrf)
			if resp.StatusCode != c.want {
				t.Fatalf("状态码 = %d，期望 %d", resp.StatusCode, c.want)
			}
			if dk.removedProj != "" {
				t.Fatal("被拒绝时不应执行下线")
			}
		})
	}
}

func TestComposeDownOK(t *testing.T) {
	dk := &stubDocker{removedN: 2}
	ts := newComposeServer(t, true, dk)

	resp := postJSON(t, ts, "/api/docker/compose/down?project=app", "", true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", resp.StatusCode)
	}
	if dk.removedProj != "app" {
		t.Fatalf("下线项目 = %q，期望 app", dk.removedProj)
	}
}

// 缺少 project 参数时返回 400。
func TestComposeDownMissingProject(t *testing.T) {
	dk := &stubDocker{}
	ts := newComposeServer(t, true, dk)

	resp := postJSON(t, ts, "/api/docker/compose/down", "", true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("状态码 = %d，期望 400", resp.StatusCode)
	}
	if dk.removedProj != "" {
		t.Fatal("参数缺失时不应执行下线")
	}
}
