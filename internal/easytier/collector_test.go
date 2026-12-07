// easytier 包采集器测试：快照写入、分项错误容错与只读接口不触发进程调用。
package easytier

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCLI 构造一个按子命令返回固定内容的假 easytier-cli。
//
// 真实调用形如 `easytier-cli -p <portal> -o json <子命令>`，
// 子命令位置不固定，因此这里遍历全部参数按名匹配。
// 脚本同时把被调用的子命令记录到 trace 文件，
// 用于断言只读接口确实没有再 fork 进程。
//
// failing 中的子命令以非零码退出，用于模拟子命令执行失败。
func fakeCLI(t *testing.T, trace string, outputs map[string]string, failing ...string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-cli.sh")
	var body strings.Builder
	body.WriteString("#!/bin/sh\n")
	body.WriteString("for a in \"$@\"; do echo \"$a\" >> " + trace + "\n")
	body.WriteString("case \"$a\" in\n")
	for _, cmd := range failing {
		body.WriteString("  " + cmd + ")\n    echo 'boom' >&2\n    exit 1\n    ;;\n")
	}
	for cmd, out := range outputs {
		body.WriteString("  " + cmd + ")\n")
		body.WriteString("    cat <<'GOMONEOF'\n" + out + "\nGOMONEOF\n")
		body.WriteString("    exit 0\n    ;;\n")
	}
	body.WriteString("esac\n")
	body.WriteString("done\n")
	body.WriteString("echo '{}'\n")
	if err := os.WriteFile(script, []byte(body.String()), 0o755); err != nil {
		t.Fatalf("写入假 CLI: %v", err)
	}
	return script
}

// 采集成功的场景：五个子命令都能返回内容，快照应有数据且无错误。
func TestCollectorSampleOnceSuccess(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	script := fakeCLI(t, trace, map[string]string{
		"node":      `{"peer_id":123,"hostname":"n1","ipv4_addr":"10.0.0.1/24","version":"2.6.4"}`,
		"peer":      `[{"peer_id":456,"hostname":"p1","ipv4":"10.0.0.2","cidr":"10.0.0.2/24"}]`,
		"route":     `[{"ipv4":"10.0.0.0/24","next_hop":"10.0.0.2","hostname":"p1","cost":"1"}]`,
		"stats":     `[{"name":"traffic_bytes_rx","value":100},{"name":"traffic_bytes_tx","value":200}]`,
		"connector": `[{"url":{"url":"tcp://1.2.3.4:11010"},"status":0}]`,
	})

	col := NewCollector(New(script, "127.0.0.1:15888"), 0, nil)
	col.SampleOnce(context.Background())
	snap := col.Snapshot()

	if snap.NodeErr != "" {
		t.Fatalf("节点信息不应报错: %s", snap.NodeErr)
	}
	if snap.Node.Hostname != "n1" {
		t.Fatalf("主机名 = %q, want n1", snap.Node.Hostname)
	}
	if snap.Node.VirtualIP != "10.0.0.1" {
		t.Fatalf("虚拟 IP = %q, want 10.0.0.1", snap.Node.VirtualIP)
	}
	if len(snap.Peers) != 1 {
		t.Fatalf("对端数 = %d, want 1", len(snap.Peers))
	}
	if len(snap.Routes) != 1 {
		t.Fatalf("路由数 = %d, want 1", len(snap.Routes))
	}
	if snap.Traffic.RxBytes != 100 {
		t.Fatalf("接收字节 = %d, want 100", snap.Traffic.RxBytes)
	}
	if len(snap.Connectors) != 1 {
		t.Fatalf("连接器数 = %d, want 1", len(snap.Connectors))
	}
	if snap.At == 0 {
		t.Fatal("应记录采集时间")
	}
}

// 单个子命令失败时，其它字段仍应正常，失败项单独记录错误。
func TestCollectorPartialFailure(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	script := fakeCLI(t, trace, map[string]string{
		"node": `{"hostname":"n1","ipv4_addr":"10.0.0.1/24"}`,
		// peer 故意执行失败，模拟子命令失败。
	}, "peer")

	col := NewCollector(New(script, "127.0.0.1:15888"), 0, nil)
	col.SampleOnce(context.Background())
	snap := col.Snapshot()

	if snap.NodeErr != "" {
		t.Fatalf("节点信息不应报错: %s", snap.NodeErr)
	}
	if snap.Node.Hostname != "n1" {
		t.Fatalf("主机名 = %q, want n1", snap.Node.Hostname)
	}
	if snap.PeersErr == "" {
		t.Fatal("对端采集失败应记录错误")
	}
	// 失败项的列表应为空而不是残留上一次的数据。
	if len(snap.Peers) != 0 {
		t.Fatalf("对端数 = %d, want 0", len(snap.Peers))
	}
}

// 只读接口读快照，不应再 fork 进程。
func TestSourceReadsSnapshotWithoutForking(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	script := fakeCLI(t, trace, map[string]string{
		"node":      `{"hostname":"n1","ipv4_addr":"10.0.0.1/24"}`,
		"peer":      `[{"peer_id":456,"hostname":"p1","ipv4":"10.0.0.2"}]`,
		"route":     `[{"ipv4":"10.0.0.0/24","next_hop":"10.0.0.2"}]`,
		"stats":     `[{"name":"traffic_bytes_rx","value":100}]`,
		"connector": `[{"url":{"url":"tcp://1.2.3.4:11010"},"status":0}]`,
	})

	col := NewCollector(New(script, "127.0.0.1:15888"), 0, nil)
	col.SampleOnce(context.Background())

	src := NewSource(col, New(script, "127.0.0.1:15888"))

	// 清空记录，之后只调用只读接口。
	if err := os.WriteFile(trace, nil, 0o644); err != nil {
		t.Fatalf("清空记录: %v", err)
	}

	ctx := context.Background()
	if _, err := src.Node(ctx); err != nil {
		t.Fatalf("Node: %v", err)
	}
	if _, err := src.Peers(ctx); err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if _, err := src.Routes(ctx); err != nil {
		t.Fatalf("Routes: %v", err)
	}
	if _, err := src.Stats(ctx); err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if _, err := src.Connectors(ctx); err != nil {
		t.Fatalf("Connectors: %v", err)
	}
	if _, err := src.InstallStatus(ctx); err != nil {
		t.Fatalf("InstallStatus: %v", err)
	}

	b, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("读取记录: %v", err)
	}
	if len(strings.TrimSpace(string(b))) != 0 {
		t.Fatalf("只读接口不应再 fork 进程，实际调用了: %s", string(b))
	}
}

// 采集失败时 Source 应返回对应错误，供接口层提示原因。
func TestSourceReturnsErrorOnFailure(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	script := fakeCLI(t, trace, map[string]string{}, "node", "peer", "route", "stats", "connector")

	col := NewCollector(New(script, "127.0.0.1:15888"), 0, nil)
	col.SampleOnce(context.Background())
	src := NewSource(col, New(script, "127.0.0.1:15888"))

	if _, err := src.Node(context.Background()); err == nil {
		t.Fatal("采集失败时 Node 应返回错误")
	}
	if src.Err() == "" {
		t.Fatal("Err 应返回错误描述")
	}
}

// 默认采集周期应为 10 秒。
func TestCollectorDefaultInterval(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	script := fakeCLI(t, trace, map[string]string{})
	col := NewCollector(New(script, "127.0.0.1:15888"), 0, nil)
	if col.interval.Seconds() != 10 {
		t.Fatalf("默认采集周期 = %v, want 10s", col.interval)
	}
}

// fakeStatus 是安装状态提供者的桩件，记录被调用的次数。
type fakeStatus struct {
	// calls 为采集次数。
	calls int
	// st 为返回的安装状态。
	st Status
}

// Status 返回固定安装状态并累加调用次数。
func (f *fakeStatus) Status(context.Context) Status {
	f.calls++
	return f.st
}

// 安装状态应由后台采集器降频刷新，只读接口直接读快照。
func TestCollectorCachesInstallStatus(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	script := fakeCLI(t, trace, map[string]string{
		"node":      `{"hostname":"n1","ipv4_addr":"10.0.0.1/24"}`,
		"peer":      `[]`,
		"route":     `[]`,
		"stats":     `[]`,
		"connector": `[]`,
	})
	inst := &fakeStatus{st: Status{Installed: true, InstallPath: "/opt/easytier"}}

	col := NewCollector(New(script, "127.0.0.1:15888"), 0, inst)
	col.SampleOnce(context.Background())
	if inst.calls != 1 {
		t.Fatalf("安装状态采集次数 = %d, want 1", inst.calls)
	}

	// 未到刷新周期时沿用上一轮结果，不重复采集。
	col.SampleOnce(context.Background())
	if inst.calls != 1 {
		t.Fatalf("安装状态采集次数 = %d, want 1（未到刷新周期不应重复采集）", inst.calls)
	}

	src := NewSource(col, New(script, "127.0.0.1:15888"))
	st, err := src.InstallStatus(context.Background())
	if err != nil {
		t.Fatalf("InstallStatus: %v", err)
	}
	if !st.Installed {
		t.Fatal("应返回缓存的安装状态")
	}
	if st.InstallPath != "/opt/easytier" {
		t.Fatalf("安装目录 = %q, want /opt/easytier", st.InstallPath)
	}
}
