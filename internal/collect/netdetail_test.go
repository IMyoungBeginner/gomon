// 网络明细解析测试：覆盖 IPv4/IPv6 路由、resolv.conf、ARP 表、socket 统计的解析，
// 以及公网 IP 判定逻辑。
package collect

import (
	"net"
	"strings"
	"testing"

	"gomon/internal/model"
)

func TestParseIPv4Routes(t *testing.T) {
	in := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0100A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"eth0\t0000A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n" +
		"eth1\t00000000\t00000000\t0000\t0\t0\t0\t00000000\t0\t0\t0\n"
	routes := parseIPv4Routes(strings.NewReader(in))
	if len(routes) != 2 {
		t.Fatalf("期望 2 条路由，实际 %d", len(routes))
	}
	def := routes[0]
	if !def.Default || def.Destination != "0.0.0.0/0" || def.Gateway != "192.168.0.1" {
		t.Fatalf("默认路由解析错误: %+v", def)
	}
	lan := routes[1]
	if lan.Default || lan.Destination != "192.168.0.0/24" || lan.Gateway != "" {
		t.Fatalf("直连路由解析错误: %+v", lan)
	}
}

func TestParseIPv6Routes(t *testing.T) {
	const zero = "00000000000000000000000000000000"
	in := zero + " 00 " + zero + " 00 " + zero + " 00000000 00000000 00000000 00000001 eth0\n" +
		"fe800000000000000000000000000000 40 " + zero + " 00 " + zero + " 00000400 00000000 00000000 00000001 eth1\n"
	routes := parseIPv6Routes(strings.NewReader(in))
	if len(routes) != 2 {
		t.Fatalf("期望 2 条路由，实际 %d", len(routes))
	}
	if !routes[0].Default || routes[0].Destination != "::/0" {
		t.Fatalf("IPv6 默认路由解析错误: %+v", routes[0])
	}
	if routes[1].Destination != "fe80::/64" || routes[1].Iface != "eth1" {
		t.Fatalf("IPv6 网段解析错误: %+v", routes[1])
	}
}

func TestParseResolvConf(t *testing.T) {
	in := "# 注释\nnameserver 8.8.8.8\nnameserver 2001:4860:4860::8888  # 末尾注释\nsearch lan local\n"
	info := parseResolvConf([]byte(in))
	if len(info.Servers) != 2 || info.Servers[0] != "8.8.8.8" || info.Servers[1] != "2001:4860:4860::8888" {
		t.Fatalf("DNS 服务器解析错误: %+v", info.Servers)
	}
	if len(info.Search) != 2 || info.Search[0] != "lan" {
		t.Fatalf("搜索域解析错误: %+v", info.Search)
	}
}

func TestParseARP(t *testing.T) {
	in := "IP address       HW type     Flags       HW address            Mask     Device\n" +
		"192.168.0.1      0x1         0x2         aa:bb:cc:dd:ee:ff     *        eth0\n" +
		"192.168.0.2      0x1         0x0         00:00:00:00:00:00     *        eth0\n" +
		"192.168.0.3      0x1         0x6         AA:BB:CC:00:11:22     *        eth0\n"
	entries := parseARP(strings.NewReader(in))
	if len(entries) != 2 {
		t.Fatalf("期望 2 条有效邻居，实际 %d", len(entries))
	}
	if entries[0].State != "reachable" || entries[0].MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("可达条目解析错误: %+v", entries[0])
	}
	if entries[1].State != "permanent" || entries[1].MAC != "aa:bb:cc:00:11:22" {
		t.Fatalf("永久条目解析错误: %+v", entries[1])
	}
}

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"100.64.0.1", false},
		{"127.0.0.1", false},
		{"169.254.1.1", false},
		{"224.0.0.1", false},
		{"0.0.0.0", false},
		{"192.0.2.1", false},
		{"198.18.0.1", false},
		{"203.0.113.9", false},
		{"240.0.0.1", false},
		{"2001:4860:4860::8888", true},
		{"2400:3200::1", true},
		{"fe80::1", false},
		{"fd00::1", false},
		{"2001:db8::1", false},
		{"::1", false},
	}
	for _, c := range cases {
		if got := isPublicIP(net.ParseIP(c.ip)); got != c.want {
			t.Errorf("isPublicIP(%s) = %v，期望 %v", c.ip, got, c.want)
		}
	}
}

func TestPublicIPsFromIfaces(t *testing.T) {
	static := map[string]ifaceStatic{
		"eth0": {addrs: []model.IfaceAddr{
			{Family: "inet", Addr: "1.1.1.1/32"},
			{Family: "inet6", Addr: "2001:4860:4860::8888/128"},
		}},
		"wlan0": {addrs: []model.IfaceAddr{{Family: "inet", Addr: "192.168.1.5/24"}}},
		"cgn":   {addrs: []model.IfaceAddr{{Family: "inet", Addr: "100.64.1.2/10"}}},
	}
	got := publicIPsFromIfaces(static)
	if len(got) != 2 {
		t.Fatalf("期望 2 个公网地址，实际 %d: %+v", len(got), got)
	}
	if got[0].Family != "ipv4" || got[0].Addr != "1.1.1.1" || got[0].Iface != "eth0" {
		t.Fatalf("IPv4 公网地址解析错误: %+v", got[0])
	}
	if got[1].Family != "ipv6" || got[1].Addr != "2001:4860:4860::8888" {
		t.Fatalf("IPv6 公网地址解析错误: %+v", got[1])
	}
}

func TestParseSockStat(t *testing.T) {
	in := "sockets: used 500\n" +
		"TCP: inuse 10 orphan 1 tw 5 alloc 12 mem 3\n" +
		"UDP: inuse 4 mem 1\n" +
		"TCP6: inuse 2\n" +
		"UDP6: inuse 1\n"
	got := parseSockStat(strings.NewReader(in))
	if got.Sockets != 500 || got.TCPInUse != 10 || got.TCPOrphan != 1 || got.TCPTimeWait != 5 ||
		got.UDPInUse != 4 || got.TCP6InUse != 2 || got.UDP6InUse != 1 {
		t.Fatalf("sockstat 解析错误: %+v", got)
	}
}
