// 配置加载测试：验证体检模式豁免启动校验、损坏配置文件的容错，
// 以及普通模式下非回环监听且无密码时应拒绝启动。
package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiagnoseSkipsStartupValidation(t *testing.T) {
	cfg, err := Load([]string{"--diagnose", "--host", "0.0.0.0"})
	if err != nil {
		t.Fatalf("体检模式不应因监听地址失败: %v", err)
	}
	if !cfg.Diagnose {
		t.Fatal("Diagnose 未置位")
	}
}

func TestDiagnoseToleratesBrokenConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load([]string{"--diagnose", "--config", path})
	if err != nil {
		t.Fatalf("体检模式应忽略损坏配置: %v", err)
	}
	if cfg.Port != 8080 {
		t.Fatalf("回退默认端口 = %d, want 8080", cfg.Port)
	}
}

func TestNormalModeRejectsNonLoopbackWithoutPassword(t *testing.T) {
	if _, err := Load([]string{"--host", "0.0.0.0"}); err == nil {
		t.Fatal("普通模式应拒绝非回环地址无密码启动")
	}
}

func TestEasyTierConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"easytier":{"cli":"/opt/et-cli","rpc_portal":"127.0.0.1:15899"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load([]string{"--config", path})
	if err != nil {
		t.Fatalf("加载配置: %v", err)
	}
	if cfg.EasyTier.CLI != "/opt/et-cli" {
		t.Fatalf("配置文件中的 CLI = %q, want /opt/et-cli", cfg.EasyTier.CLI)
	}
	if cfg.EasyTier.RPCPortal != "127.0.0.1:15899" {
		t.Fatalf("配置文件中的 RPC = %q, want 127.0.0.1:15899", cfg.EasyTier.RPCPortal)
	}

	t.Setenv("GOMON_EASYTIER_CLI", "/env/et-cli")
	t.Setenv("GOMON_EASYTIER_RPC", "127.0.0.1:15900")
	cfg, err = Load([]string{"--config", path})
	if err != nil {
		t.Fatalf("加载配置: %v", err)
	}
	if cfg.EasyTier.CLI != "/env/et-cli" {
		t.Fatalf("环境变量应覆盖配置文件, got %q", cfg.EasyTier.CLI)
	}
	if cfg.EasyTier.RPCPortal != "127.0.0.1:15900" {
		t.Fatalf("环境变量应覆盖配置文件, got %q", cfg.EasyTier.RPCPortal)
	}

	cfg, err = Load([]string{"--config", path, "--easytier-cli", "/flag/et-cli"})
	if err != nil {
		t.Fatalf("加载配置: %v", err)
	}
	if cfg.EasyTier.CLI != "/flag/et-cli" {
		t.Fatalf("命令行应覆盖环境变量, got %q", cfg.EasyTier.CLI)
	}
}

// --easytier-expose 与 GOMON_EASYTIER_EXPOSE 应能开启组网暴露模式。
func TestEasyTierExposeFlag(t *testing.T) {
	cfg, err := Load([]string{"--easytier-expose"})
	if err != nil {
		t.Fatalf("加载配置: %v", err)
	}
	if !cfg.EasyTier.Expose {
		t.Fatal("--easytier-expose 应开启组网暴露模式")
	}

	t.Setenv("GOMON_EASYTIER_EXPOSE", "1")
	cfg, err = Load(nil)
	if err != nil {
		t.Fatalf("加载配置: %v", err)
	}
	if !cfg.EasyTier.Expose {
		t.Fatal("GOMON_EASYTIER_EXPOSE=1 应开启组网暴露模式")
	}
}

// 应用虚拟 IP：无密码时不得监听非回环地址。
func TestApplyEasyTierHost(t *testing.T) {
	cfg := &Config{Host: "0.0.0.0", Port: 8080}
	if err := cfg.ApplyEasyTierHost("10.126.126.1"); err == nil {
		t.Fatal("无密码时不应允许绑定虚拟 IP")
	}
	if cfg.Host != "0.0.0.0" {
		t.Fatalf("失败时不应改动监听地址, got %q", cfg.Host)
	}

	cfg = &Config{Host: "0.0.0.0", Port: 8080, Salt: "s", PasswordHash: HashPassword("s", "p")}
	if err := cfg.ApplyEasyTierHost("10.126.126.1"); err != nil {
		t.Fatalf("有密码时应允许绑定虚拟 IP: %v", err)
	}
	if cfg.Host != "10.126.126.1" {
		t.Fatalf("监听地址 = %q, want 10.126.126.1", cfg.Host)
	}

	cfg = &Config{Host: "0.0.0.0", Port: 8080, Salt: "s", PasswordHash: HashPassword("s", "p")}
	if err := cfg.ApplyEasyTierHost("bad-ip"); err == nil {
		t.Fatal("非法 IP 应报错")
	}
	if err := cfg.ApplyEasyTierHost(""); err == nil {
		t.Fatal("空 IP 应报错")
	}
}
