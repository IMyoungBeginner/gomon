// EasyTier 本体的安装与卸载。
//
// 复用官方安装脚本（https://raw.githubusercontent.com/EasyTier/EasyTier/main/script/install.sh），
// 下载时优先走 GitHub 代理（默认 ghfast.top），失败自动回退到直连，
// 与官方文档给出的 `install --gh-proxy https://ghfast.top/` 用法一致。
//
// 安全约束：
//   - 脚本来源地址与代理地址均为内置常量，不接受外部输入，避免变成任意脚本执行入口；
//   - 脚本落盘到独立临时目录并以 0700 权限保存，执行后清理；
//   - 卸载只允许作用于官方安装路径，不接受任意路径参数。
package easytier

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// officialScriptURL 为官方安装脚本地址。
	officialScriptURL = "https://raw.githubusercontent.com/EasyTier/EasyTier/main/script/install.sh"

	// defaultGHProxy 为默认 GitHub 代理前缀，国内网络下用于加速下载。
	defaultGHProxy = "https://ghfast.top/"

	// installPath 为官方脚本的默认安装目录，也是卸载时唯一允许清理的路径。
	installPath = "/opt/easytier"
)

// ErrRootRequired 表示当前操作需要 root 权限。
var ErrRootRequired = errors.New("该操作需要 root 权限")

// ErrInstallFailed 表示官方脚本执行失败。
var ErrInstallFailed = errors.New("EasyTier 安装失败")

// ErrUninstallFailed 表示官方脚本卸载失败。
var ErrUninstallFailed = errors.New("EasyTier 卸载失败")

// ErrAlreadyInstalled 表示安装目录中已存在 EasyTier。
//
// 官方脚本在检测到已安装时会打印提示并 exit 0，若不预检就会把「未安装」
// 误报成「安装成功」，因此这里提前拦截并提示先卸载。
var ErrAlreadyInstalled = errors.New("EasyTier 已安装，如需重装请先卸载")

// Installer 负责调用官方脚本完成 EasyTier 的安装与卸载。
type Installer struct {
	// ghProxy 为 GitHub 代理前缀，留空表示直连。
	ghProxy string
	// directURL 为官方脚本的直连地址。
	directURL string
	// timeout 为单次脚本执行的超时，安装过程需下载二进制，耗时较长。
	timeout time.Duration
}

// NewInstaller 创建 Installer。ghProxy 为空时使用默认代理。
func NewInstaller(ghProxy string) *Installer {
	p := strings.TrimSpace(ghProxy)
	if p == "" {
		p = defaultGHProxy
	}
	return &Installer{
		ghProxy:   p,
		directURL: officialScriptURL,
		timeout:   10 * time.Minute,
	}
}

// Status 描述本机 EasyTier 的安装状态。
type Status struct {
	// Installed 表示官方安装目录中是否存在 easytier-core。
	Installed bool `json:"installed"`
	// CLIInstalled 表示 PATH 中是否有 easytier-cli。
	CLIInstalled bool `json:"cli_installed"`
	// InstallPath 为官方安装目录。
	InstallPath string `json:"install_path"`
	// CoreVersion 为已安装的 easytier-core 版本，未安装时为空。
	CoreVersion string `json:"core_version"`
	// ServiceActive 表示 easytier@default 单元是否处于运行状态。
	ServiceActive bool `json:"service_active"`
}

// Status 查询本机 EasyTier 的安装状态。
func (i *Installer) Status(ctx context.Context) Status {
	st := Status{
		InstallPath: installPath,
		CLIInstalled: func() bool {
			_, err := exec.LookPath(defaultCLI)
			return err == nil
		}(),
	}
	if _, err := os.Stat(filepath.Join(installPath, "easytier-core")); err == nil {
		st.Installed = true
	}
	if st.Installed {
		st.CoreVersion = coreVersion(ctx)
	}
	st.ServiceActive = serviceActive(ctx)
	return st
}

// coreVersion 读取 easytier-core 的版本号。
func coreVersion(ctx context.Context) string {
	forkMu.Lock()
	defer forkMu.Unlock()

	out, err := exec.CommandContext(ctx, filepath.Join(installPath, "easytier-core"), "--version").Output()
	if err != nil {
		return ""
	}
	return firstLine(string(out))
}

// serviceActive 查询 easytier@default 单元是否在运行。
func serviceActive(ctx context.Context) bool {
	forkMu.Lock()
	defer forkMu.Unlock()

	cmd := exec.CommandContext(ctx, "systemctl", "is-active", "easytier@default")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "active"
}

// Install 通过官方脚本安装 EasyTier。
//
// 会依次尝试代理与直连两个地址，任一成功即返回。
func (i *Installer) Install(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return ErrRootRequired
	}
	// 官方脚本检测到已安装会直接 exit 0，必须提前拦截，否则会把未安装误报成成功。
	if _, err := os.Stat(filepath.Join(installPath, "easytier-core")); err == nil {
		return ErrAlreadyInstalled
	}

	script, err := i.fetchScript(ctx)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(script))

	// 官方脚本参数：install --gh-proxy <代理>。
	//
	// 必须带 --skip-folder-fix：脚本默认会把安装路径改写成 <路径>/easytier，
	// 那样会装到 /opt/easytier/easytier，与 Status 检查的 /opt/easytier 不一致，
	// 卸载时也会 rm -rf 到错误目录。
	args := i.installArgs()

	out, err := i.runScript(ctx, args...)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrInstallFailed, summarize(out, err))
	}
	return nil
}

// installArgs 拼装官方脚本的安装参数。
func (i *Installer) installArgs() []string {
	// 首个参数为脚本路径，其余为脚本参数。
	args := []string{"install", "--skip-folder-fix"}
	if i.ghProxy != "" {
		args = append(args, "--gh-proxy", i.ghProxy)
	} else {
		args = append(args, "--no-gh-proxy")
	}
	return args
}

// Uninstall 通过官方脚本卸载 EasyTier。
func (i *Installer) Uninstall(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return ErrRootRequired
	}

	script, err := i.fetchScript(ctx)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(script))

	// 官方脚本的 uninstall 接受安装路径参数，限定为官方目录，避免误删其他路径。
	//
	// 参数顺序有讲究：脚本先取第一个非 -- 开头的参数当安装路径，
	// 之后再解析选项，因此路径必须放在 --skip-folder-fix 前面。
	// --skip-folder-fix 保证脚本按原路径清理，而不是再套一层 easytier 子目录。
	args := append([]string{script}, i.uninstallArgs()...)

	out, err := i.runScript(ctx, args...)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrUninstallFailed, summarize(out, err))
	}
	return nil
}

// uninstallArgs 拼装官方脚本的卸载参数。
//
// 安装路径必须排在选项之前：脚本先取第一个非 -- 开头的参数当作安装路径。
func (i *Installer) uninstallArgs() []string {
	return []string{"uninstall", installPath, "--skip-folder-fix"}
}

// fetchScript 下载官方安装脚本，代理优先、失败回退直连。
func (i *Installer) fetchScript(ctx context.Context) (string, error) {
	urls := []string{}
	if i.ghProxy != "" {
		urls = append(urls, i.ghProxy+i.directURL)
	}
	urls = append(urls, i.directURL)

	var lastErr error
	for _, u := range urls {
		data, err := i.download(ctx, u)
		if err == nil && len(data) > 0 {
			return i.saveScript(data)
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = errors.New("下载内容为空")
		}
	}
	return "", fmt.Errorf("下载官方安装脚本失败: %w", lastErr)
}

// download 抓取指定 URL 的内容。
func (i *Installer) download(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// 限制读取体积，官方脚本约 17KB，超过 1MB 视为异常。
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// saveScript 把脚本写入独立临时目录并返回路径。
func (i *Installer) saveScript(data []byte) (string, error) {
	dir, err := os.MkdirTemp("", "gomon-easytier-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return path, nil
}

// runScript 执行落盘脚本并返回合并后的输出。
func (i *Installer) runScript(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, i.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "bash", args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	if ctx.Err() != nil {
		return out, fmt.Errorf("执行超时")
	}
	return out, err
}

// summarize 从脚本输出中提炼一行可读信息。
func summarize(out string, err error) string {
	line := ""
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if strings.Contains(l, "Error") || strings.Contains(l, "error") ||
			strings.Contains(l, "failed") || strings.Contains(l, "Failed") {
			line = stripANSI(l)
			break
		}
	}
	if line == "" {
		line = stripANSI(firstLine(out))
	}
	if line == "" && err != nil {
		line = err.Error()
	}
	return line
}

// stripANSI 去掉终端颜色转义序列，便于在网页上直接展示。
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\x1b' {
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return strings.TrimSpace(b.String())
}
