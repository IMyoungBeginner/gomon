// Compose 部署相关纯函数测试：项目名校验、compose 来源校验与参数拼装。
package docker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateComposeSpec(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(good, []byte("services:\n  web:\n    image: nginx\n"), 0o600); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	notFile := filepath.Join(dir, "sub")
	if err := os.Mkdir(notFile, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}

	cases := []struct {
		name string
		spec ComposeSpec
		ok   bool
	}{
		{"内联内容", ComposeSpec{Project: "myapp", Content: "services: {}"}, true},
		{"主机文件", ComposeSpec{Project: "myapp", File: good}, true},
		{"带工作目录", ComposeSpec{Project: "myapp", Content: "services: {}", Dir: "/srv/app"}, true},
		{"空项目名", ComposeSpec{Content: "services: {}"}, false},
		{"大写项目名", ComposeSpec{Project: "MyApp", Content: "services: {}"}, false},
		{"项目名以分隔符开头", ComposeSpec{Project: "-app", Content: "services: {}"}, false},
		{"项目名含点", ComposeSpec{Project: "my.app", Content: "services: {}"}, false},
		{"项目名过长", ComposeSpec{Project: strings.Repeat("a", 64), Content: "services: {}"}, false},
		{"同时给文件与内容", ComposeSpec{Project: "myapp", File: good, Content: "services: {}"}, false},
		{"两者都缺", ComposeSpec{Project: "myapp"}, false},
		{"文件不存在", ComposeSpec{Project: "myapp", File: filepath.Join(dir, "nope.yaml")}, false},
		{"相对路径文件", ComposeSpec{Project: "myapp", File: "compose.yaml"}, false},
		{"文件路径含 ..", ComposeSpec{Project: "myapp", File: filepath.Join(dir, "..", "compose.yaml")}, false},
		{"路径是目录", ComposeSpec{Project: "myapp", File: notFile}, false},
		{"相对工作目录", ComposeSpec{Project: "myapp", Content: "services: {}", Dir: "app"}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateComposeSpec(c.spec)
			if c.ok && err != nil {
				t.Fatalf("期望通过，得到错误: %v", err)
			}
			if !c.ok && err == nil {
				t.Fatal("期望被拒绝，但通过了校验")
			}
		})
	}
}

func TestComposeArgs(t *testing.T) {
	cases := []struct {
		name     string
		spec     ComposeSpec
		wantFile string
		wantDir  string
	}{
		{"内联内容", ComposeSpec{Project: "app", Content: "services: {}"}, "-", ""},
		{"内联内容带目录", ComposeSpec{Project: "app", Content: "services: {}", Dir: "/srv/app"}, "-", "/srv/app"},
		{"主机文件", ComposeSpec{Project: "app", File: "/srv/app/compose.yaml"}, "/srv/app/compose.yaml", ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args, _, err := composeArgs(c.spec)
			if err != nil {
				t.Fatalf("composeArgs: %v", err)
			}
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "-p app") {
				t.Fatalf("参数缺少项目名: %v", args)
			}
			if !strings.Contains(joined, "-f "+c.wantFile) && !strings.Contains(joined, "-f=-") {
				t.Fatalf("参数缺少 compose 文件: %v", args)
			}
			if c.wantFile == "-" && !strings.Contains(joined, "-f -") {
				t.Fatalf("内联内容应使用标准输入: %v", args)
			}
			if c.wantDir != "" && !strings.Contains(joined, "--project-directory "+c.wantDir) {
				t.Fatalf("参数缺少工作目录: %v", args)
			}
			if !strings.HasSuffix(joined, "up -d") {
				t.Fatalf("参数应以 up -d 结尾: %v", args)
			}
			if strings.Contains(joined, "--ansi never") == false {
				t.Fatalf("参数应禁用颜色输出: %v", args)
			}
		})
	}
}

func TestComposeSummary(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want string
	}{
		{"错误行", "Creating network\nERROR: failed to pull image\n", "ERROR: failed to pull image"},
		{"失败行", "something\nfailed to solve: denied\n", "failed to solve: denied"},
		{"回退首行", "  \nplain output line\nsecond\n", "plain output line"},
		{"空输出", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := composeSummary(c.out); got != c.want {
				t.Fatalf("得到 %q，期望 %q", got, c.want)
			}
		})
	}
}

func TestTailOutput(t *testing.T) {
	if got := tailOutput("abcdef", 3); got != "def" {
		t.Fatalf("得到 %q，期望 def", got)
	}
	if got := tailOutput("abc", 10); got != "abc" {
		t.Fatalf("得到 %q，期望 abc", got)
	}
}
