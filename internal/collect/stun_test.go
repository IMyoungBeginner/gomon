// STUN 解析与 NAT 分类测试：覆盖 Binding 响应解析（XOR-MAPPED-ADDRESS / MAPPED-ADDRESS）
// 与 NAT 类型判定逻辑。
package collect

import (
	"encoding/binary"
	"net"
	"testing"
)

func xorMappedIPv4(ip net.IP, port int) []byte {
	v := make([]byte, 8)
	v[0] = 0
	v[1] = 0x01
	binary.BigEndian.PutUint16(v[2:4], uint16(port)^uint16(stunMagicCookie>>16))
	var magic [4]byte
	binary.BigEndian.PutUint32(magic[:], stunMagicCookie)
	for i := 0; i < 4; i++ {
		v[4+i] = ip.To4()[i] ^ magic[i]
	}
	return v
}

func TestParseSTUNBinding(t *testing.T) {
	var txid [12]byte
	for i := range txid {
		txid[i] = byte(i + 1)
	}
	attr := xorMappedIPv4(net.IPv4(1, 2, 3, 4), 5678)

	msg := make([]byte, 20+4+len(attr))
	binary.BigEndian.PutUint16(msg[0:2], 0x0101)
	binary.BigEndian.PutUint16(msg[2:4], uint16(4+len(attr)))
	binary.BigEndian.PutUint32(msg[4:8], stunMagicCookie)
	copy(msg[8:20], txid[:])
	binary.BigEndian.PutUint16(msg[20:22], 0x0020)
	binary.BigEndian.PutUint16(msg[22:24], uint16(len(attr)))
	copy(msg[24:], attr)

	m, err := parseSTUNBinding(msg, txid)
	if err != nil {
		t.Fatalf("解析 STUN 响应失败: %v", err)
	}
	if !m.ip.Equal(net.IPv4(1, 2, 3, 4)) || m.port != 5678 {
		t.Fatalf("映射地址解析错误: %s:%d", m.ip, m.port)
	}

	// 事务 ID 不匹配应被拒绝。
	var other [12]byte
	if _, err := parseSTUNBinding(msg, other); err == nil {
		t.Fatal("事务 ID 不匹配时应当报错")
	}
}

func TestClassifyNAT(t *testing.T) {
	local := net.IPv4(192, 168, 1, 2)
	a := stunMapping{ip: net.IPv4(1, 1, 1, 1), port: 5000}
	c := stunMapping{ip: net.IPv4(1, 1, 1, 1), port: 5001}

	cases := []struct {
		name     string
		mappings []stunMapping
		servers  int
		behind   bool
		typ      string
	}{
		{"无 NAT", []stunMapping{{ip: local, port: 4000}}, 1, false, "none"},
		{"锥形 NAT", []stunMapping{a, a}, 2, true, "cone"},
		{"对称 NAT", []stunMapping{a, c}, 2, true, "symmetric"},
		{"仅一个服务器", []stunMapping{a}, 1, true, "unknown"},
	}
	for _, tc := range cases {
		behind, typ := classifyNAT(local, tc.mappings, tc.servers)
		if behind != tc.behind || typ != tc.typ {
			t.Errorf("%s: 得到 (%v, %s)，期望 (%v, %s)", tc.name, behind, typ, tc.behind, tc.typ)
		}
	}
}
