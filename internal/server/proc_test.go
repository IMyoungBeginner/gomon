// 进程终止接口测试：覆盖开关关闭、缺少 CSRF 头、非法 PID 与 action 等拒绝路径，
// 以及正常终止与底层错误传播。
package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gomon/internal/model"
)

// errTest 用于模拟底层终止失败。
var errTest = errors.New("终止失败")

// killSource 记录被调用的终止请求，便于断言。
type killSource struct {
	stubSource
	killedPID    int
	killedAction model.KillAction
	killErr      error
}

func (s *killSource) KillProc(pid int, action model.KillAction) error {
	s.killedPID = pid
	s.killedAction = action
	return s.killErr
}

func newKillServer(t *testing.T, allowKill bool, src Source) *httptest.Server {
	t.Helper()
	cfg := testConfig(false)
	cfg.Proc.AllowKill = allowKill
	srv, err := New(cfg, src, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.handler)
	t.Cleanup(ts.Close)
	return ts
}

// postKill 发起带 CSRF 头的终止请求。
func postKill(t *testing.T, ts *httptest.Server, form url.Values) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/proc/kill", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Requested-With", "gomon")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestProcKillDisabledByDefault(t *testing.T) {
	src := &killSource{}
	ts := newKillServer(t, false, src)

	resp := postKill(t, ts, url.Values{"pid": {"1234"}, "action": {"term"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("未开启开关时状态码 = %d, 期望 403", resp.StatusCode)
	}
	if src.killedPID != 0 {
		t.Fatal("未开启开关时不应执行终止")
	}
}

func TestProcKillTerm(t *testing.T) {
	src := &killSource{}
	ts := newKillServer(t, true, src)

	resp := postKill(t, ts, url.Values{"pid": {"1234"}, "action": {"term"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200", resp.StatusCode)
	}
	if src.killedPID != 1234 {
		t.Fatalf("终止的 PID = %d, 期望 1234", src.killedPID)
	}
	if src.killedAction != model.KillTerm {
		t.Fatalf("终止方式 = %q, 期望 term", src.killedAction)
	}
}

func TestProcKillKillAction(t *testing.T) {
	src := &killSource{}
	ts := newKillServer(t, true, src)

	resp := postKill(t, ts, url.Values{"pid": {"88"}, "action": {"kill"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200", resp.StatusCode)
	}
	if src.killedAction != model.KillKill {
		t.Fatalf("终止方式 = %q, 期望 kill", src.killedAction)
	}
}

func TestProcKillRejectsCSRF(t *testing.T) {
	src := &killSource{}
	ts := newKillServer(t, true, src)

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/proc/kill",
		strings.NewReader(url.Values{"pid": {"1234"}, "action": {"term"}}.Encode()))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 头时状态码 = %d, 期望 403", resp.StatusCode)
	}
	if src.killedPID != 0 {
		t.Fatal("CSRF 校验失败时不应执行终止")
	}
}

func TestProcKillRejectsBadInput(t *testing.T) {
	src := &killSource{}
	ts := newKillServer(t, true, src)

	cases := []url.Values{
		{"pid": {"abc"}, "action": {"term"}},
		{"pid": {"0"}, "action": {"term"}},
		{"pid": {"-5"}, "action": {"term"}},
		{"pid": {"1234"}, "action": {"restart"}},
	}
	for _, form := range cases {
		resp := postKill(t, ts, form)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("表单 %v 状态码 = %d, 期望 400", form, resp.StatusCode)
		}
	}
	if src.killedPID != 0 {
		t.Fatal("参数非法时不应执行终止")
	}
}

func TestProcKillPropagatesError(t *testing.T) {
	src := &killSource{killErr: errTest}
	ts := newKillServer(t, true, src)

	resp := postKill(t, ts, url.Values{"pid": {"1234"}, "action": {"term"}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("状态码 = %d, 期望 400", resp.StatusCode)
	}
}

func TestMetaExposesProcKill(t *testing.T) {
	src := &killSource{}
	ts := newKillServer(t, true, src)

	resp, err := http.Get(ts.URL + "/api/meta")
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()

	body := readAll(t, resp)
	if !strings.Contains(body, `"proc_kill":true`) {
		t.Fatalf("/api/meta 未包含 proc_kill=true: %s", body)
	}
}

// readAll 读取响应体全部内容。
func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应体: %v", err)
	}
	return string(b)
}
