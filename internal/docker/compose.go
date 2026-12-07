// Compose 部署：调用 docker compose 命令行部署项目，并按项目标签下线项目。
//
// 部署走官方 CLI 而不是自己解析 YAML：Compose 规范（含 profiles、depends_on、
// extends、变量插值等）由官方实现维护，自己解析容易出现行为偏差。
// 命令通过标准输入接收内联内容，不会把用户输入拼进命令行参数。
//
// 下线则直接用 Engine API 按标签清理容器与网络：它不依赖原始 compose 文件，
// 因此面板部署之外、由用户在主机上自行创建的 Compose 项目同样可以下线。
//
// 安全约束：
//   - 项目名仅允许小写字母、数字、下划线与连字符，且必须以字母或数字开头；
//   - 主机 compose 文件必须是已存在的绝对路径，且不含 ".." 片段；
//   - 部署与下线都会改动系统状态，必须由 server 层配合 allow_destructive 开关。
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// composeMaxContent 限制内联 compose 内容的大小，避免超大输入拖垮面板。
	composeMaxContent = 1 << 20

	// composeOutputLimit 限制返回给前端的命令输出长度，超出时保留末尾。
	composeOutputLimit = 32 << 10

	// composeTimeout 为单次部署的超时；部署可能需要拉取镜像，耗时较长。
	composeTimeout = 15 * time.Minute

	// composeProbeTimeout 为探测 docker compose 是否可用的超时。
	composeProbeTimeout = 10 * time.Second
)

// composeProjectPattern 校验 Compose 项目名：Compose 要求小写字母、数字、
// 下划线与连字符，且不能以分隔符开头。
var composeProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ComposeSpec 描述一次 Compose 部署请求。
type ComposeSpec struct {
	// Project 为 Compose 项目名，用于隔离容器与网络。
	Project string
	// Content 为内联的 compose 文件内容；与 File 二选一。
	Content string
	// File 为主机上的 compose 文件绝对路径；与 Content 二选一。
	File string
	// Dir 为内联内容的相对路径基准目录（绝对路径），留空则使用临时目录。
	Dir string
}

// ValidateComposeSpec 校验部署参数：项目名合法，且 compose 来源唯一且可用。
func ValidateComposeSpec(spec ComposeSpec) error {
	if !composeProjectPattern.MatchString(spec.Project) {
		return fmt.Errorf("无效的项目名: %q", spec.Project)
	}
	switch {
	case spec.File != "" && spec.Content != "":
		return errors.New("compose 文件与内联内容只能二选一")
	case spec.File == "" && spec.Content == "":
		return errors.New("缺少 compose 文件或内容")
	case spec.File != "":
		return validateComposeFile(spec.File)
	default:
		if len(spec.Content) > composeMaxContent {
			return fmt.Errorf("compose 内容超过 %d KB 上限", composeMaxContent>>10)
		}
		if spec.Dir != "" && !filepath.IsAbs(spec.Dir) {
			return errors.New("工作目录必须是绝对路径")
		}
		return nil
	}
}

// validateComposeFile 校验主机上的 compose 文件：必须是绝对路径、存在且为普通文件。
func validateComposeFile(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("compose 文件路径必须是绝对路径")
	}
	clean := filepath.Clean(path)
	for _, seg := range strings.Split(clean, string(filepath.Separator)) {
		if seg == ".." {
			return errors.New("compose 文件路径不能包含 ..")
		}
	}
	st, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("compose 文件不可访问: %w", err)
	}
	if !st.Mode().IsRegular() {
		return errors.New("compose 文件不是普通文件")
	}
	if st.Size() > composeMaxContent {
		return fmt.Errorf("compose 文件超过 %d KB 上限", composeMaxContent>>10)
	}
	return nil
}

// ComposeAvailable 报告本机是否可用 docker compose 命令。
func (m *Manager) ComposeAvailable(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, composeProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "compose", "version")
	return cmd.Run() == nil
}

// ComposeDeploy 执行 docker compose up -d，返回命令输出的末尾片段。
//
// 命令会阻塞到 compose 结束：拉取镜像可能耗时较长，因此使用较长的超时。
func (m *Manager) ComposeDeploy(ctx context.Context, spec ComposeSpec) (string, error) {
	if err := ValidateComposeSpec(spec); err != nil {
		return "", err
	}
	args, workdir, err := composeArgs(spec)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, composeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = workdir
	cmd.Env = m.composeEnv()
	if spec.Content != "" {
		cmd.Stdin = strings.NewReader(spec.Content)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	out := tailOutput(buf.String(), composeOutputLimit)
	if ctx.Err() != nil {
		return out, errors.New("docker compose 执行超时")
	}
	if err != nil {
		return out, fmt.Errorf("docker compose 执行失败: %s", composeSummary(out))
	}
	return out, nil
}

// composeArgs 拼装 docker compose 参数，并返回相对路径的基准工作目录。
func composeArgs(spec ComposeSpec) ([]string, string, error) {
	args := []string{"compose", "--ansi", "never", "-p", spec.Project}
	workdir := spec.Dir
	if spec.File != "" {
		args = append(args, "-f", spec.File)
		workdir = filepath.Dir(spec.File)
	} else {
		// 内联内容从标准输入读取，避免用户内容进入命令行参数。
		args = append(args, "-f", "-")
		if spec.Dir != "" {
			args = append(args, "--project-directory", spec.Dir)
		}
	}
	if workdir == "" {
		// 目录名带上项目名，便于用户识别并清理；
		// 该目录可能承载 bind mount 的宿主路径，因此部署后不主动删除。
		tmp, err := os.MkdirTemp("", "gomon-compose-"+spec.Project+"-")
		if err != nil {
			return nil, "", fmt.Errorf("创建临时工作目录失败: %w", err)
		}
		workdir = tmp
	}
	args = append(args, "up", "-d")
	return args, workdir, nil
}

// composeEnv 组装子进程环境变量：显式指定 DOCKER_HOST，
// 让 CLI 与面板访问同一个 Docker 守护进程。
func (m *Manager) composeEnv() []string {
	env := os.Environ()
	if m.socket != "" {
		env = append(env, "DOCKER_HOST=unix://"+m.socket)
	}
	return env
}

// RemoveProject 移除 Compose 项目下的容器与网络，返回被移除的容器数。
//
// 数据卷按 Docker Compose 的 down 语义保留，避免误删用户数据。
func (m *Manager) RemoveProject(ctx context.Context, project string) (int, error) {
	if !composeProjectPattern.MatchString(project) {
		return 0, fmt.Errorf("无效的项目名: %q", project)
	}
	items, err := m.List(ctx)
	if err != nil {
		return 0, err
	}
	removed := 0
	var firstErr error
	for _, c := range items {
		if c.Project != project {
			continue
		}
		// v=0 表示不删除数据卷，与 docker compose down 的默认行为一致。
		if _, err := m.cli.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(c.ID)+"?force=1&v=0"); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed++
	}

	// 容器移除后再删网络，否则网络仍被容器占用会导致删除失败。
	nets, err := m.listNetworks(ctx)
	if err != nil {
		return removed, err
	}
	for _, n := range nets {
		if n.Labels["com.docker.compose.project"] != project {
			continue
		}
		if _, err := m.cli.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(n.ID)); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return removed, firstErr
}

// network 是 Docker 网络的精简信息。
type network struct {
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
}

// listNetworks 列出本机网络。
func (m *Manager) listNetworks(ctx context.Context) ([]network, error) {
	body, err := m.cli.do(ctx, http.MethodGet, "/networks")
	if err != nil {
		return nil, err
	}
	var raw []network
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析网络列表失败: %w", err)
	}
	return raw, nil
}

// tailOutput 保留输出末尾的 limit 个字节，超出时丢弃开头部分。
func tailOutput(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[len(s)-limit:]
}

// composeSummary 从命令输出中提炼一行可读的错误信息。
func composeSummary(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "error") || strings.Contains(lower, "failed") {
			return stripANSI(line)
		}
	}
	return stripANSI(firstNonEmptyLine(out))
}

// firstNonEmptyLine 返回输出中的第一行非空内容。
func firstNonEmptyLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return s
		}
	}
	return ""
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
