// easytier 包配置编辑测试：密钥脱敏、密钥合并、语法校验与落盘备份。
package easytier

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 原始配置样例，含 network_secret。
const sampleConfig = `hostname = "young's ubuntu"
instance_name = "YHome"
dhcp = true
listeners = [
    "tcp://0.0.0.0:11010",
]

[network_identity]
network_name = "YHome"
network_secret = "Yome_3558902518"

[[peer]]
uri = "tcp://47.109.56.60:11010"
`

// maskSecret 应把 network_secret 的值替换成占位符，其余内容原样保留。
func TestMaskSecret(t *testing.T) {
	got := maskSecret(sampleConfig)
	if strings.Contains(got, "Yome_3558902518") {
		t.Fatalf("脱敏后不应出现真实密钥:\n%s", got)
	}
	if !strings.Contains(got, secretPlaceholder) {
		t.Fatalf("脱敏后应出现占位符:\n%s", got)
	}
	// 其它内容不应被改动。
	for _, keep := range []string{`hostname = "young's ubuntu"`, `network_name = "YHome"`, `uri = "tcp://47.109.56.60:11010"`} {
		if !strings.Contains(got, keep) {
			t.Fatalf("脱敏后丢失内容 %q:\n%s", keep, got)
		}
	}
}

// 脱敏后的文本再保存（不填新密钥）应还原成原值。
func TestRestoreSecretKeepsOriginal(t *testing.T) {
	got := restoreSecret(maskSecret(sampleConfig), sampleConfig)
	if !strings.Contains(got, `network_secret = "Yome_3558902518"`) {
		t.Fatalf("占位符应还原为原密钥:\n%s", got)
	}
}

// 原文件没有密钥时，保存占位符的那一行应被移除（视为用户主动删除）。
func TestRestoreSecretRemovesLineWhenOriginalMissing(t *testing.T) {
	original := "[network_identity]\nnetwork_name = \"YHome\"\n"
	got := restoreSecret(maskSecret(original), original)
	if strings.Contains(got, secretPlaceholder) {
		t.Fatalf("原文件没有密钥时不应留下占位符:\n%s", got)
	}
	if strings.Contains(got, secretKey) {
		t.Fatalf("原文件没有密钥时不应留下该键:\n%s", got)
	}
}

// 填了新密钥时，配置中的密钥应被替换为新值。
func TestApplySecretReplacesValue(t *testing.T) {
	got, err := applySecret(maskSecret(sampleConfig), "new-secret")
	if err != nil {
		t.Fatalf("applySecret: %v", err)
	}
	if !strings.Contains(got, `network_secret = "new-secret"`) {
		t.Fatalf("应写入新密钥:\n%s", got)
	}
	if strings.Contains(got, secretPlaceholder) {
		t.Fatalf("不应残留占位符:\n%s", got)
	}
}

// 配置里没有该键时，应在 [network_identity] 段内补一行。
func TestApplySecretInsertsInSection(t *testing.T) {
	base := "[network_identity]\nnetwork_name = \"YHome\"\n\n[flags]\ndev_name = \"easytier\"\n"
	got, err := applySecret(base, "abc")
	if err != nil {
		t.Fatalf("applySecret: %v", err)
	}
	if !strings.Contains(got, `network_secret = "abc"`) {
		t.Fatalf("应补上密钥行:\n%s", got)
	}
	// 密钥必须落在 network_identity 段内，而不是后面的段。
	idx := strings.Index(got, secretKey)
	secIdx := strings.Index(got, "[flags]")
	if idx < 0 || secIdx < 0 || idx > secIdx {
		t.Fatalf("密钥应写在 [network_identity] 段内:\n%s", got)
	}
}

// 没有 network_identity 段时应报错，避免把密钥写进错误的段。
func TestApplySecretWithoutSection(t *testing.T) {
	base := "hostname = \"n1\"\n"
	if _, err := applySecret(base, "abc"); err == nil {
		t.Fatal("缺少 [network_identity] 段时应报错")
	}
}

// hasSecretKey 应正确识别密钥键是否存在。
func TestHasSecretKey(t *testing.T) {
	if !hasSecretKey(sampleConfig) {
		t.Fatal("应识别出 network_secret")
	}
	if hasSecretKey("hostname = \"n1\"\n") {
		t.Fatal("没有密钥时不应返回 true")
	}
}

// 其它段里的同名键不应被当作组网密钥处理。
func TestMaskSecretIgnoresOtherSections(t *testing.T) {
	content := "[other]\nnetwork_secret = \"keepme\"\n"
	got := maskSecret(content)
	if !strings.Contains(got, "keepme") {
		t.Fatalf("其它段的同名键不应被脱敏:\n%s", got)
	}
}

// withTempPaths 把配置文件路径指向临时目录，便于测试落盘流程。
func withTempPaths(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	oldPath, oldBackup, oldCore := configPath, configBackupPath, corePath
	configPath = filepath.Join(dir, "default.conf")
	configBackupPath = filepath.Join(dir, "default.conf.bak")
	corePath = oldCore
	t.Cleanup(func() {
		configPath, configBackupPath, corePath = oldPath, oldBackup, oldCore
	})
	return dir
}

// 保存配置应落盘、备份原文件，并在未填新密钥时保留原密钥。
func TestSaveConfigKeepsSecretAndBacksUp(t *testing.T) {
	withTempPaths(t)
	if _, err := os.Stat(corePath); err != nil {
		t.Skip("本机没有 easytier-core，跳过语法校验相关用例")
	}
	if err := os.WriteFile(configPath, []byte(sampleConfig), 0o644); err != nil {
		t.Fatalf("写入原始配置: %v", err)
	}

	if err := saveConfigFile(maskSecret(sampleConfig), ""); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	got, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("读取保存结果: %v", err)
	}
	if !strings.Contains(string(got), `network_secret = "Yome_3558902518"`) {
		t.Fatalf("应保留原密钥:\n%s", string(got))
	}
	if !strings.Contains(string(got), `network_name = "YHome"`) {
		t.Fatalf("其余内容应保留:\n%s", string(got))
	}

	// 原文件应被备份。
	backup, err := os.ReadFile(configBackupPath)
	if err != nil {
		t.Fatalf("读取备份: %v", err)
	}
	if string(backup) != sampleConfig {
		t.Fatalf("备份内容 = %q, want 原配置", string(backup))
	}
}

// 语法不合法的配置不应落盘，原文件保持不变。
func TestSaveConfigRejectsInvalidTOML(t *testing.T) {
	withTempPaths(t)
	if _, err := os.Stat(corePath); err != nil {
		t.Skip("本机没有 easytier-core，跳过语法校验相关用例")
	}
	if err := os.WriteFile(configPath, []byte(sampleConfig), 0o644); err != nil {
		t.Fatalf("写入原始配置: %v", err)
	}

	bad := "[network_identity\nnetwork_name = \"YHome\"\n"
	err := saveConfigFile(bad, "")
	if err == nil {
		t.Fatal("语法不合法时应报错")
	}
	if !errors.Is(err, ErrConfigInvalid) {
		t.Fatalf("错误 = %v, want ErrConfigInvalid", err)
	}
	got, _ := os.ReadFile(configPath)
	if string(got) != sampleConfig {
		t.Fatalf("校验失败时不应改动配置文件，实际 = %q", string(got))
	}
}

// 读取配置时应脱敏密钥，并带上路径与修改时间。
func TestReadConfigMasksSecret(t *testing.T) {
	withTempPaths(t)
	if err := os.WriteFile(configPath, []byte(sampleConfig), 0o644); err != nil {
		t.Fatalf("写入原始配置: %v", err)
	}

	got, err := ReadConfig()
	if err != nil {
		t.Fatalf("ReadConfig: %v", err)
	}
	if got.Path != configPath {
		t.Fatalf("路径 = %q, want %q", got.Path, configPath)
	}
	if !got.HasSecret {
		t.Fatal("应标记存在密钥")
	}
	if strings.Contains(got.Content, "Yome_3558902518") {
		t.Fatalf("返回内容不应包含真实密钥:\n%s", got.Content)
	}
	if got.ModifiedAt == 0 {
		t.Fatal("应返回修改时间")
	}
}

// 配置文件不存在时应返回可识别的错误。
func TestReadConfigNotFound(t *testing.T) {
	withTempPaths(t)
	if _, err := ReadConfig(); err != ErrConfigNotFound {
		t.Fatalf("错误 = %v, want ErrConfigNotFound", err)
	}
}
