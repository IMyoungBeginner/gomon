// EasyTier 安装/卸载模块测试：脚本下载、参数拼装、输出提炼与权限校验。
package easytier

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestNewInstallerDefaultProxy(t *testing.T) {
	// 未指定代理时应使用内置默认代理。
	if got := NewInstaller("").ghProxy; got != defaultGHProxy {
		t.Fatalf("默认代理 = %q, want %q", got, defaultGHProxy)
	}
	// 指定代理应以 "/" 结尾才能正确拼接原始地址。
	if got := NewInstaller("https://example.com/").ghProxy; got != "https://example.com/" {
		t.Fatalf("代理 = %q, want https://example.com/", got)
	}
}

// fetchScript 应优先使用代理，代理失败后回退直连。
func TestFetchScriptFallsBackToDirect(t *testing.T) {
	var hits []string

	// 代理地址返回 404，直连地址返回正常脚本内容。
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "proxy")
		w.WriteHeader(http.StatusNotFound)
	}))
	defer proxy.Close()

	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "direct")
		_, _ = w.Write([]byte("#!/bin/bash\necho ok\n"))
	}))
	defer direct.Close()

	inst := NewInstaller("")
	// 覆盖内置地址以指向测试服务器。
	inst.ghProxy = proxy.URL + "/"
	inst.directURL = direct.URL + "/install.sh"

	script, err := inst.fetchScript(context.Background())
	if err != nil {
		t.Fatalf("fetchScript: %v", err)
	}
	defer os.RemoveAll(strings.TrimSuffix(script, "/install.sh"))

	data, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("读取脚本失败: %v", err)
	}
	if !strings.Contains(string(data), "echo ok") {
		t.Fatalf("脚本内容不对: %s", data)
	}

	// 代理与直连都应被访问过，且直连在代理之后。
	if len(hits) != 2 || hits[0] != "proxy" || hits[1] != "direct" {
		t.Fatalf("请求顺序 = %v, want [proxy direct]", hits)
	}
}

// 代理成功时不应再请求直连。
func TestFetchScriptPrefersProxy(t *testing.T) {
	directHit := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#!/bin/bash\n"))
	}))
	defer proxy.Close()

	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHit = true
		_, _ = w.Write([]byte("#!/bin/bash\n"))
	}))
	defer direct.Close()

	inst := NewInstaller("")
	inst.ghProxy = proxy.URL + "/"
	inst.directURL = direct.URL + "/install.sh"

	script, err := inst.fetchScript(context.Background())
	if err != nil {
		t.Fatalf("fetchScript: %v", err)
	}
	defer os.RemoveAll(strings.TrimSuffix(script, "/install.sh"))

	if directHit {
		t.Fatal("代理成功后不应再访问直连地址")
	}
}

// 下载内容为空时应报错。
func TestFetchScriptEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	inst := NewInstaller("")
	inst.ghProxy = srv.URL + "/"
	inst.directURL = srv.URL + "/install.sh"

	if _, err := inst.fetchScript(context.Background()); err == nil {
		t.Fatal("空内容应返回错误")
	}
}

// 下载失败（全部地址不可用）时应报错。
func TestFetchScriptAllFailed(t *testing.T) {
	inst := NewInstaller("http://127.0.0.1:1/")
	inst.directURL = "http://127.0.0.1:1/install.sh"
	if _, err := inst.fetchScript(context.Background()); err == nil {
		t.Fatal("全部地址失败时应返回错误")
	}
}

// saveScript 应把脚本写入 0700 权限的临时目录。
func TestSaveScriptPermissions(t *testing.T) {
	inst := NewInstaller("")
	path, err := inst.saveScript([]byte("#!/bin/bash\n"))
	if err != nil {
		t.Fatalf("saveScript: %v", err)
	}
	defer os.RemoveAll(strings.TrimSuffix(path, "/install.sh"))

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("权限 = %v, want 0700", fi.Mode().Perm())
	}
}

// summarize 应提炼出含错误关键词的行，并去掉 ANSI 转义。
func TestSummarize(t *testing.T) {
	cases := []struct {
		name string
		out  string
		err  error
		want string
	}{
		{"含错误行", "installing...\nError: download failed\ndone", nil, "Error: download failed"},
		{"无错误行取首行", "installing...\ndone", nil, "installing..."},
		{"去除颜色码", "\x1b[31mError: boom\x1b[0m", nil, "Error: boom"},
		{"无输出时回退到错误信息", "   \n  ", errors.New("exit status 1"), "exit status 1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := summarize(c.out, c.err)
			if got != c.want {
				t.Fatalf("summarize = %q, want %q", got, c.want)
			}
		})
	}
}

// 非 root 环境下的安装与卸载应返回 ErrRootRequired。
func TestInstallRequiresRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("当前为 root 环境，跳过权限校验")
	}
	inst := NewInstaller("")
	if err := inst.Install(context.Background()); !errors.Is(err, ErrRootRequired) {
		t.Fatalf("Install = %v, want ErrRootRequired", err)
	}
	if err := inst.Uninstall(context.Background()); !errors.Is(err, ErrRootRequired) {
		t.Fatalf("Uninstall = %v, want ErrRootRequired", err)
	}
}

// Status 应返回安装目录且不因未安装而报错。
func TestStatusAlwaysReportsPath(t *testing.T) {
	inst := NewInstaller("")
	st := inst.Status(context.Background())
	if st.InstallPath != installPath {
		t.Fatalf("安装目录 = %q, want %q", st.InstallPath, installPath)
	}
}

// stripANSI 应移除全部转义序列。
func TestStripANSI(t *testing.T) {
	cases := map[string]string{
		"\x1b[31mred\x1b[0m":  "red",
		"plain":               "plain",
		"\x1b[1;32mok\x1b[0m": "ok",
	}
	for in, want := range cases {
		if got := stripANSI(in); got != want {
			t.Fatalf("stripANSI(%q) = %q, want %q", in, got, want)
		}
	}
}

// 官方脚本默认会把安装路径改写成 <路径>/easytier，
// 必须带 --skip-folder-fix 才能装到 /opt/easytier 本身。
func TestInstallArgsKeepInstallPath(t *testing.T) {
	args := NewInstaller("").installArgs()
	if !containsArg(args, "--skip-folder-fix") {
		t.Fatalf("安装参数 = %v, 应含 --skip-folder-fix", args)
	}
	if !containsArg(args, "--gh-proxy") {
		t.Fatalf("安装参数 = %v, 应含 --gh-proxy", args)
	}
}

// 直连模式下应使用 --no-gh-proxy。
func TestInstallArgsNoProxy(t *testing.T) {
	inst := NewInstaller("")
	inst.ghProxy = ""
	args := inst.installArgs()
	if !containsArg(args, "--no-gh-proxy") {
		t.Fatalf("安装参数 = %v, 应含 --no-gh-proxy", args)
	}
	if containsArg(args, "--gh-proxy") {
		t.Fatalf("安装参数 = %v, 不应含 --gh-proxy", args)
	}
}

// 卸载参数必须把安装路径放在选项之前：脚本先取第一个非 -- 开头的参数。
func TestUninstallArgsPathFirst(t *testing.T) {
	args := NewInstaller("").uninstallArgs()
	if len(args) < 3 {
		t.Fatalf("卸载参数 = %v, 参数不足", args)
	}
	if args[0] != "uninstall" {
		t.Fatalf("卸载参数 = %v, 第 1 项应为 uninstall", args)
	}
	if args[1] != installPath {
		t.Fatalf("卸载参数 = %v, 第 2 项应为安装路径 %q", args, installPath)
	}
	if !containsArg(args, "--skip-folder-fix") {
		t.Fatalf("卸载参数 = %v, 应含 --skip-folder-fix", args)
	}
}

// containsArg 判断切片中是否含有指定元素。
func containsArg(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
