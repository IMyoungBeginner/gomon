// 本文件实现 EasyTier 配置文件的读取与编辑。
//
// 配置文件是 TOML 文本，默认实例的路径固定为 /opt/easytier/config/default.conf，
// 与 easytier@default 单元的 ExecStart 参数对应。
//
// 安全约束：
//   - 路径固定，不接受外部传入任意路径，避免变成任意文件读写入口；
//   - network_secret 为组网密钥，读取时以占位符替换，真实值绝不下发到前端；
//     保存时占位符表示「密钥未改动」，原样保留；
//   - 落盘前用 easytier-core --check-config 校验语法，不通过则不写文件；
//   - 写入前备份原文件，并用「临时文件 + rename」保证原子性。
package easytier

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	// configPath 为默认实例的配置文件路径，与 easytier@default 单元对应。
	//
	// 路径固定，不接受外部传入；这里用变量而非常量只是为了测试时能指向临时目录。
	configPath = "/opt/easytier/config/default.conf"

	// configBackupPath 为配置文件的备份路径。
	configBackupPath = "/opt/easytier/config/default.conf.bak"

	// corePath 为 easytier-core 可执行文件路径，用于语法校验。
	corePath = "/opt/easytier/easytier-core"
)

const (
	// secretPlaceholder 是 network_secret 的掩码占位符。
	//
	// 前端看到它表示「密钥未改动」，保存时原样保留原值；
	// 用户也可以在独立的输入框里填新密钥来替换。
	secretPlaceholder = "__GOMON_KEEP_SECRET__"

	// secretKey 为组网密钥在配置文件中的键名。
	secretKey = "network_secret"

	// networkSection 为存放组网身份的 TOML 段名。
	networkSection = "[network_identity]"
)

// ErrConfigNotFound 表示 EasyTier 配置文件不存在。
var ErrConfigNotFound = errors.New("未找到 EasyTier 配置文件")

// ErrConfigInvalid 表示配置内容未通过语法校验。
var ErrConfigInvalid = errors.New("配置语法校验未通过")

// ConfigContent 是脱敏后的 EasyTier 配置。
type ConfigContent struct {
	// Path 为配置文件路径。
	Path string `json:"path"`
	// Content 为脱敏后的配置文本，network_secret 的值被替换为占位符。
	Content string `json:"content"`
	// HasSecret 表示配置中存在 network_secret 键。
	HasSecret bool `json:"has_secret"`
	// ModifiedAt 为配置文件最后修改时间（Unix 秒）。
	ModifiedAt int64 `json:"modified_at"`
}

// ReadConfig 读取配置文件，并把 network_secret 的值替换为占位符。
func ReadConfig() (ConfigContent, error) {
	b, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ConfigContent{}, ErrConfigNotFound
		}
		return ConfigContent{}, fmt.Errorf("读取配置文件失败: %w", err)
	}
	out := ConfigContent{
		Path:      configPath,
		Content:   maskSecret(string(b)),
		HasSecret: hasSecretKey(string(b)),
	}
	if fi, err := os.Stat(configPath); err == nil {
		out.ModifiedAt = fi.ModTime().Unix()
	}
	return out, nil
}

// SaveConfig 保存配置文件。
//
// secret 非空时用它替换 network_secret；secret 为空时占位符保留原文件的密钥。
// 保存成功后调用方需自行重启 easytier@default 让新配置生效。
func SaveConfig(content, secret string) error {
	if os.Geteuid() != 0 {
		return ErrRootRequired
	}
	return saveConfigFile(content, secret)
}

// saveConfigFile 执行落盘流程：合并密钥、校验语法、备份、原子替换。
func saveConfigFile(content, secret string) error {
	if strings.TrimSpace(content) == "" {
		return errors.New("配置内容不能为空")
	}

	original, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrConfigNotFound
		}
		return fmt.Errorf("读取配置文件失败: %w", err)
	}

	final := content
	if s := strings.TrimSpace(secret); s != "" {
		final, err = applySecret(final, s)
		if err != nil {
			return err
		}
	} else {
		final = restoreSecret(final, string(original))
	}

	// 语法不过就不落盘，避免把组网服务改到起不来。
	if err := checkConfig(final); err != nil {
		return err
	}
	if err := backupConfig(original); err != nil {
		return err
	}
	return writeConfig([]byte(final))
}

// checkConfig 用 easytier-core --check-config 校验配置语法。
//
// 该子命令只做语法与字段校验，不建立网络连接，退出码非 0 即为不通过。
func checkConfig(content string) error {
	tmp, err := os.CreateTemp("", "gomon-et-config-*.toml")
	if err != nil {
		return fmt.Errorf("创建临时配置文件失败: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return fmt.Errorf("写入临时配置文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时配置文件失败: %w", err)
	}

	core := corePath
	if _, err := os.Stat(core); err != nil {
		return fmt.Errorf("未找到 %s，无法校验配置", core)
	}
	cmd := exec.Command(core, "-c", tmp.Name(), "--check-config")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: 请检查 TOML 语法与字段名", ErrConfigInvalid)
	}
	return nil
}

// backupConfig 把原文件备份到 default.conf.bak。
func backupConfig(original []byte) error {
	if err := os.WriteFile(configBackupPath, original, 0o644); err != nil {
		return fmt.Errorf("备份配置文件失败: %w", err)
	}
	return nil
}

// writeConfig 原子写入配置文件：先写同目录临时文件，再 rename 覆盖。
func writeConfig(content []byte) error {
	dir := filepath.Dir(configPath)
	tmp, err := os.CreateTemp(dir, ".gomon-et-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时配置文件失败: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return fmt.Errorf("写入临时配置文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时配置文件失败: %w", err)
	}
	// 保留原权限，官方脚本生成的配置通常是 0644。
	if fi, err := os.Stat(configPath); err == nil {
		_ = os.Chmod(tmpName, fi.Mode().Perm())
	}
	if err := os.Rename(tmpName, configPath); err != nil {
		return fmt.Errorf("替换配置文件失败: %w", err)
	}
	return nil
}

// RestartService 重启 easytier@default 单元，让新配置生效。
func RestartService(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return ErrRootRequired
	}
	cmd := exec.CommandContext(ctx, "systemctl", "restart", "easytier@default")
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := firstLine(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("重启组网服务失败: %s", msg)
	}
	return nil
}

// maskSecret 把 network_secret 的值替换为占位符。
func maskSecret(content string) string {
	lines := strings.Split(content, "\n")
	inSection := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inSection = trimmed == networkSection
			continue
		}
		if inSection && isSecretLine(trimmed) {
			lines[i] = replaceSecretValue(line, secretPlaceholder)
		}
	}
	return strings.Join(lines, "\n")
}

// hasSecretKey 判断配置里是否存在 network_secret 键。
func hasSecretKey(content string) bool {
	inSection := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inSection = trimmed == networkSection
			continue
		}
		if inSection && isSecretLine(trimmed) {
			return true
		}
	}
	return false
}

// restoreSecret 把占位符换回原文件里的密钥值。
//
// 原文件没有该键时，视为用户主动删掉了这一行，连同该行一起移除。
func restoreSecret(content, original string) string {
	lines := strings.Split(content, "\n")
	secret, ok := secretValue(original)
	out := make([]string, 0, len(lines))
	inSection := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inSection = trimmed == networkSection
			out = append(out, line)
			continue
		}
		if inSection && isSecretLine(trimmed) {
			if !ok {
				// 原文件没有密钥，用户是删掉了这一行，尊重用户操作。
				continue
			}
			out = append(out, replaceSecretValue(line, secret))
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// applySecret 把 network_secret 写为指定值。
//
// 配置里没有该键时在 [network_identity] 段内补一行；
// 连该段都不存在时返回错误，避免把密钥写进错误的段。
func applySecret(content, secret string) (string, error) {
	lines := strings.Split(content, "\n")
	inSection := false
	found := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inSection = trimmed == networkSection
			continue
		}
		if inSection && isSecretLine(trimmed) {
			lines[i] = replaceSecretValue(line, secret)
			found = true
		}
	}
	if found {
		return strings.Join(lines, "\n"), nil
	}

	// 没有该键：在 [network_identity] 段末补一行。
	insertAt := -1
	inSection = false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			if inSection {
				break
			}
			inSection = trimmed == networkSection
			continue
		}
		if inSection {
			insertAt = i
		}
	}
	if insertAt < 0 {
		return "", fmt.Errorf("配置中没有 %s 段，无法写入组网密钥", networkSection)
	}
	lines = append(lines[:insertAt+1], append([]string{secretKey + " = " + strconv.Quote(secret)}, lines[insertAt+1:]...)...)
	return strings.Join(lines, "\n"), nil
}

// secretValue 从配置文本中取出 network_secret 的值。
func secretValue(content string) (string, bool) {
	inSection := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inSection = trimmed == networkSection
			continue
		}
		if inSection && isSecretLine(trimmed) {
			_, val, ok := splitKV(trimmed)
			if !ok {
				return "", false
			}
			return strings.Trim(strings.TrimSpace(val), `"'`), true
		}
	}
	return "", false
}

// isSecretLine 判断一行是否是 network_secret 的赋值。
func isSecretLine(line string) bool {
	key, _, ok := splitKV(line)
	return ok && key == secretKey
}

// splitKV 拆出 TOML 行的键与值部分。
func splitKV(line string) (key, val string, ok bool) {
	eq := strings.Index(line, "=")
	if eq < 0 {
		return "", "", false
	}
	key = strings.Trim(strings.TrimSpace(line[:eq]), `"'`)
	if key == "" {
		return "", "", false
	}
	return key, line[eq+1:], true
}

// replaceSecretValue 保留行首与键名部分，只替换右侧的值。
func replaceSecretValue(line, value string) string {
	eq := strings.Index(line, "=")
	if eq < 0 {
		return line
	}
	return line[:eq+1] + " " + strconv.Quote(value)
}
