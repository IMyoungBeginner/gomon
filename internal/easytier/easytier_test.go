// easytier 包测试：CLI 输出解析、敏感字段过滤与连接器地址校验。
package easytier

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// 依据真实 easytier-cli 输出裁剪的样例，config 中含 network_secret。
const sampleNode = `{
  "peer_id": 3910293669,
  "hostname": "yhome-node",
  "version": "2.6.4",
  "ipv4_addr": "10.144.144.1",
  "inst_id": "b1f2c3d4-0000-1111-2222-333344445555",
  "listeners": ["tcp://0.0.0.0:11010", "udp://0.0.0.0:11010"],
  "feature_flag": {"is_public_server": false},
  "stun_info": {"udp_nat_type": 3, "public_ip": ["1.2.3.4"], "last_update_time": 1700000000},
  "config": "[network_identity]\nnetwork_name = \"YHome\"\nnetwork_secret = \"super-secret-value\"\n"
}`

func TestParseNetworkName(t *testing.T) {
	cases := []struct {
		name   string
		config string
		want   string
	}{
		{"常规", "[network_identity]\nnetwork_name = \"YHome\"\nnetwork_secret = \"s\"\n", "YHome"},
		{"单引号", "[network_identity]\nnetwork_name = 'Home'\n", "Home"},
		{"带行尾注释", "[network_identity]\nnetwork_name = \"YHome\" # 组网名\n", "YHome"},
		{"缺少字段", "[network_identity]\nnetwork_secret = \"s\"\n", ""},
		{"不在该段", "[flags]\nnetwork_name = \"Wrong\"\n", ""},
		{"空配置", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseNetworkName(c.config); got != c.want {
				t.Fatalf("parseNetworkName = %q, want %q", got, c.want)
			}
		})
	}
}

// parseNetworkName 不得泄漏 network_secret 的值。
func TestParseNetworkNameDoesNotLeakSecret(t *testing.T) {
	cfg := "[network_identity]\nnetwork_name = \"YHome\"\nnetwork_secret = \"super-secret-value\"\n"
	name := parseNetworkName(cfg)
	if strings.Contains(name, "super-secret-value") {
		t.Fatalf("网络名中泄漏了密钥: %q", name)
	}
}

// Node 解析后不得包含任何密钥字段。
func TestNodeDoesNotLeakSecret(t *testing.T) {
	var raw rawNode
	if err := json.Unmarshal([]byte(sampleNode), &raw); err != nil {
		t.Fatalf("解析样例失败: %v", err)
	}
	node := Node{
		NetworkName: parseNetworkName(raw.Config),
		PublicIP:    firstString(raw.Stun.PublicIP),
		NATType:     natTypeLabel(raw.Stun.UDPNatType),
	}
	out, err := json.Marshal(node)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	if strings.Contains(string(out), "super-secret-value") {
		t.Fatalf("Node JSON 泄漏了密钥: %s", out)
	}
	if strings.Contains(string(out), "secret") {
		t.Fatalf("Node JSON 含有 secret 字段: %s", out)
	}
	if node.NetworkName != "YHome" {
		t.Fatalf("网络名 = %q, want %q", node.NetworkName, "YHome")
	}
	if node.NATType != "FullCone" {
		t.Fatalf("NAT 类型 = %q, want FullCone", node.NATType)
	}
}

func TestNatTypeLabel(t *testing.T) {
	cases := map[int]string{
		0: "未知", 1: "OpenInternet", 2: "NoPAT", 3: "FullCone",
		4: "Restricted", 5: "PortRestricted", 6: "SymmetricUDPFirewall",
		99: "未知",
	}
	for in, want := range cases {
		if got := natTypeLabel(in); got != want {
			t.Fatalf("natTypeLabel(%d) = %q, want %q", in, got, want)
		}
	}
}

// 虚拟 IP 解析：带掩码的地址应去掉掩码。
func TestParseVirtualIP(t *testing.T) {
	cases := map[string]string{
		"10.126.126.1/24":  "10.126.126.1",
		"10.126.126.1":     "10.126.126.1",
		" 10.126.126.1/32": "10.126.126.1",
		"":                 "",
		"not-an-ip":        "",
		"10.126.126.256":   "",
	}
	for in, want := range cases {
		if got := ParseVirtualIP(in); got != want {
			t.Fatalf("ParseVirtualIP(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFirstString(t *testing.T) {
	if got := firstString([]string{"", "  ", "1.2.3.4"}); got != "1.2.3.4" {
		t.Fatalf("firstString = %q, want 1.2.3.4", got)
	}
	if got := firstString(nil); got != "" {
		t.Fatalf("firstString(nil) = %q, want 空", got)
	}
}

// CLI 不存在时应返回 ErrNotInstalled。
func TestRunNotInstalled(t *testing.T) {
	m := New("/nonexistent/easytier-cli", "")
	_, err := m.Node(context.Background())
	if err == nil {
		t.Fatal("期望错误，实际为 nil")
	}
	if !strings.Contains(err.Error(), "easytier-cli") {
		t.Fatalf("错误信息应说明未安装: %v", err)
	}
}

// RPC 端口不可达时应返回 ErrUnavailable。
func TestRunUnavailable(t *testing.T) {
	m := New("easytier-cli", "127.0.0.1:1")
	_, err := m.Node(context.Background())
	if err == nil {
		t.Fatal("期望错误，实际为 nil")
	}
	if !strings.Contains(err.Error(), "未运行") && !strings.Contains(err.Error(), "不可达") {
		t.Fatalf("错误信息应说明未运行: %v", err)
	}
}

// 并发调用 CLI 时必须串行执行。
//
// 面板一次刷新会并发请求多个接口，每次调用都会 fork 一个进程。
// 并发 fork 会让写时复制内存翻倍，在 systemd 的 MemoryMax 上限下
// 子进程容易被内核杀掉（Rust 运行时表现为 abort，退出码 134）。
func TestRunSerializesConcurrentCalls(t *testing.T) {
	// 用一个记录进出顺序的脚本代替 easytier-cli。
	dir := t.TempDir()
	logPath := filepath.Join(dir, "trace.log")
	script := filepath.Join(dir, "fake-cli.sh")
	body := "#!/bin/sh\n" +
		"echo start >> " + logPath + "\n" +
		"sleep 0.3\n" +
		"echo end >> " + logPath + "\n" +
		"echo '{}'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("写入脚本: %v", err)
	}

	m := New(script, "127.0.0.1:15888")
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.run(context.Background(), "node")
		}()
	}
	wg.Wait()

	// 串行执行时日志必须严格 start/end 交替；若出现两个相邻的 start，
	// 说明存在并发执行，内存峰值会被放大。
	lines := strings.Fields(string(mustRead(t, logPath)))
	if len(lines) != 10 {
		t.Fatalf("日志行数 = %d, want 10（%v）", len(lines), lines)
	}
	for i := 0; i < len(lines); i += 2 {
		if lines[i] != "start" || lines[i+1] != "end" {
			t.Fatalf("第 %d 组不是 start/end，说明调用未被串行化: %v", i/2, lines)
		}
	}
}

// mustRead 读取文件内容，失败时终止测试。
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	return b
}
