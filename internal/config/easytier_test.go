// 配置持久化测试：EasyTier 暴露开关的保存与文件权限保持。
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSetEasyTierExposePersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	original := `{"host":"0.0.0.0","port":8080,"user":"admin","session_ttl":720}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}

	cfg := &Config{
		Host:       "0.0.0.0",
		Port:       8080,
		User:       "admin",
		SessionTTL: 720,
		ConfigPath: path,
	}
	if err := cfg.SetEasyTierExpose(true); err != nil {
		t.Fatalf("SetEasyTierExpose: %v", err)
	}

	// 重新读取文件，确认已落盘。
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	var got Config
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("解析配置失败: %v", err)
	}
	if !got.EasyTier.Expose {
		t.Fatal("expose 应已保存为 true")
	}
	// 其它字段不应被破坏。
	if got.Host != "0.0.0.0" || got.Port != 8080 {
		t.Fatalf("其它字段被破坏: host=%q port=%d", got.Host, got.Port)
	}
}

// 关闭开关应把 expose 写回 false。
func TestSetEasyTierExposeDisable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	original := `{"easytier":{"expose":true}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}

	cfg := &Config{ConfigPath: path, EasyTier: EasyTierConfig{Expose: true}}
	if err := cfg.SetEasyTierExpose(false); err != nil {
		t.Fatalf("SetEasyTierExpose: %v", err)
	}

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	var got Config
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("解析配置失败: %v", err)
	}
	if got.EasyTier.Expose {
		t.Fatal("expose 应已保存为 false")
	}
}

// 未指定配置文件路径时应报错而不是静默失败。
func TestSetEasyTierExposeWithoutPath(t *testing.T) {
	cfg := &Config{}
	if err := cfg.SetEasyTierExpose(true); err == nil {
		t.Fatal("无配置文件路径时应返回错误")
	}
}

// 保存时应保持原有文件权限（配置文件通常为 0600）。
func TestSetEasyTierExposeKeepsPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}

	cfg := &Config{ConfigPath: path}
	if err := cfg.SetEasyTierExpose(true); err != nil {
		t.Fatalf("SetEasyTierExpose: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限 = %v, want 0600", fi.Mode().Perm())
	}
}

// 保存时不应把全部默认值回写进配置文件，只改动 easytier.expose。
func TestSetEasyTierExposeKeepsUserKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	// 用户手写的配置，只含少量键。
	original := `{"host":"0.0.0.0","port":8080,"files":{"root":"/srv/files"}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}

	cfg := &Config{ConfigPath: path}
	if err := cfg.SetEasyTierExpose(true); err != nil {
		t.Fatalf("SetEasyTierExpose: %v", err)
	}

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("解析配置失败: %v", err)
	}

	// 用户原有的键应保留。
	if got["port"] != float64(8080) {
		t.Fatalf("port 被改动: %v", got["port"])
	}
	files, ok := got["files"].(map[string]any)
	if !ok || files["root"] != "/srv/files" {
		t.Fatalf("files 段被破坏: %v", got["files"])
	}
	// 不应回写默认的 alerts / probes / logs 等段。
	for _, k := range []string{"alerts", "probes", "logs", "net", "services"} {
		if _, exists := got[k]; exists {
			t.Fatalf("不应回写默认段 %q", k)
		}
	}
	// easytier 段应存在且 expose 为 true。
	et, ok := got["easytier"].(map[string]any)
	if !ok || et["expose"] != true {
		t.Fatalf("easytier.expose 未正确写入: %v", got["easytier"])
	}
}

// 已有 easytier 段的其它键（如 rpc_portal）在保存后应保留。
func TestSetEasyTierExposeKeepsOtherEasyTierKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	original := `{"easytier":{"cli":"/opt/easytier/easytier-cli","rpc_portal":"127.0.0.1:15888","expose":false}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}

	cfg := &Config{ConfigPath: path}
	if err := cfg.SetEasyTierExpose(true); err != nil {
		t.Fatalf("SetEasyTierExpose: %v", err)
	}

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("解析配置失败: %v", err)
	}
	et := got["easytier"].(map[string]any)
	if et["cli"] != "/opt/easytier/easytier-cli" {
		t.Fatalf("cli 被破坏: %v", et["cli"])
	}
	if et["rpc_portal"] != "127.0.0.1:15888" {
		t.Fatalf("rpc_portal 被破坏: %v", et["rpc_portal"])
	}
	if et["expose"] != true {
		t.Fatalf("expose 未更新: %v", et["expose"])
	}
}
