// NAT 类型探测：向 STUN 服务器发送 Binding 请求，读取公网映射地址，
// 据此判断出口是否处于 NAT 之后以及 NAT 的类型（全锥 / 受限锥等）。
//
// 探测在独立 goroutine 中周期执行，结果通过 publish 回调写入 atomic.Value，
// 不阻塞主采集循环；STUN 报文解析拆为纯函数（parseSTUNBinding / parseXORMapped）便于测试。
package collect

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"gomon/internal/model"
)

const (
	stunMagicCookie  = 0x2112A442
	stunQueryTimeout = 1200 * time.Millisecond
	natProbeInterval = 60 * time.Second
)

// natProber 通过多个 STUN 服务器观察同一本地端口在出口的映射，推断 NAT 类型。
type natProber struct {
	servers []string
	detail  *netDetail
}

type stunMapping struct {
	ip   net.IP
	port int
}

// run 立即探测一次，之后每分钟刷新；结果通过 publish 原子发布。
func (p *natProber) run(ctx context.Context, publish func(model.NATInfo)) {
	publish(p.probe(ctx))
	t := time.NewTicker(natProbeInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			publish(p.probe(ctx))
		}
	}
}

func (p *natProber) probe(ctx context.Context) model.NATInfo {
	info := model.NATInfo{
		Enabled:   true,
		Checked:   true,
		Type:      "unknown",
		Servers:   len(p.servers),
		CheckedAt: time.Now().Unix(),
	}
	if len(p.servers) == 0 {
		info.Enabled = false
		info.Type = "disabled"
		return info
	}

	localIP, iface := p.localRoute()
	if localIP == nil {
		info.Error = "未找到 IPv4 默认路由"
		return info
	}
	info.LocalIP = localIP.String()
	info.Iface = iface

	// 同一 socket 使用固定本地端口，才能比较不同服务器看到的映射端口。
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: localIP})
	if err != nil {
		conn, err = net.ListenUDP("udp4", nil)
	}
	if err != nil {
		info.Error = "创建 UDP 套接字失败: " + err.Error()
		return info
	}
	defer conn.Close()

	mappings := make([]stunMapping, 0, len(p.servers))
	serverIPs := map[string]bool{}
	var lastErr error
	for _, server := range p.servers {
		dctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		addr, err := resolveSTUN(dctx, server)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		m, err := stunQuery(conn, addr, stunQueryTimeout)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", server, err)
			continue
		}
		mappings = append(mappings, m)
		serverIPs[addr.IP.String()] = true
	}

	info.ServersOK = len(mappings)
	if len(mappings) == 0 {
		if lastErr != nil {
			info.Error = lastErr.Error()
		} else {
			info.Error = "STUN 服务器均不可达"
		}
		return info
	}

	behind, typ := classifyNAT(localIP, mappings, len(serverIPs))
	info.BehindNAT = behind
	info.Type = typ
	info.MappedIP = mappings[0].ip.String()
	info.MappedPort = mappings[0].port
	if typ == "unknown" && len(serverIPs) < 2 {
		info.Error = "至少需要两个不同 IP 的 STUN 服务器才能判断类型"
	}
	return info
}

// localRoute 返回 IPv4 默认路由所在网卡及其地址。
func (p *natProber) localRoute() (net.IP, string) {
	routes, _, _, _, _ := p.detail.snapshot()
	ifaces := p.detail.ifacesSnapshot(time.Now())
	for _, r := range routes {
		if r.Family != "ipv4" || !r.Default {
			continue
		}
		st, ok := ifaces[r.Iface]
		if !ok {
			continue
		}
		for _, a := range st.addrs {
			if a.Family != "inet" {
				continue
			}
			host := a.Addr
			if i := strings.IndexByte(host, '/'); i >= 0 {
				host = host[:i]
			}
			ip := net.ParseIP(host).To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			return ip, r.Iface
		}
	}
	return nil, ""
}

func resolveSTUN(ctx context.Context, server string) (*net.UDPAddr, error) {
	host, portStr, err := net.SplitHostPort(server)
	if err != nil {
		return nil, fmt.Errorf("地址无效: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("端口无效: %w", err)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if v4 := a.IP.To4(); v4 != nil {
			return &net.UDPAddr{IP: v4, Port: port}, nil
		}
	}
	return nil, errors.New("未解析到 IPv4 地址")
}

// stunQuery 在共享 UDP 套接字上发送 Binding 请求，等待匹配事务 ID 的响应。
func stunQuery(conn *net.UDPConn, addr *net.UDPAddr, timeout time.Duration) (stunMapping, error) {
	var txid [12]byte
	if _, err := rand.Read(txid[:]); err != nil {
		return stunMapping{}, err
	}
	req := make([]byte, 20)
	binary.BigEndian.PutUint16(req[0:2], 0x0001)
	binary.BigEndian.PutUint16(req[2:4], 0)
	binary.BigEndian.PutUint32(req[4:8], stunMagicCookie)
	copy(req[8:20], txid[:])

	if _, err := conn.WriteToUDP(req, addr); err != nil {
		return stunMapping{}, err
	}
	deadline := time.Now().Add(timeout)
	_ = conn.SetReadDeadline(deadline)
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return stunMapping{}, err
		}
		m, err := parseSTUNBinding(buf[:n], txid)
		if err == nil {
			return m, nil
		}
		if time.Now().After(deadline) {
			return stunMapping{}, err
		}
	}
}

func parseSTUNBinding(resp []byte, txid [12]byte) (stunMapping, error) {
	if len(resp) < 20 {
		return stunMapping{}, errors.New("STUN 响应过短")
	}
	if binary.BigEndian.Uint16(resp[0:2]) != 0x0101 {
		return stunMapping{}, errors.New("不是 Binding 成功响应")
	}
	if binary.BigEndian.Uint32(resp[4:8]) != stunMagicCookie {
		return stunMapping{}, errors.New("STUN magic cookie 不匹配")
	}
	if !bytes.Equal(resp[8:20], txid[:]) {
		return stunMapping{}, errors.New("事务 ID 不匹配")
	}
	length := int(binary.BigEndian.Uint16(resp[2:4]))
	if 20+length > len(resp) {
		return stunMapping{}, errors.New("STUN 长度越界")
	}
	for i := 20; i+4 <= 20+length; {
		atype := binary.BigEndian.Uint16(resp[i : i+2])
		alen := int(binary.BigEndian.Uint16(resp[i+2 : i+4]))
		if i+4+alen > 20+length {
			break
		}
		val := resp[i+4 : i+4+alen]
		switch atype {
		case 0x0020:
			return parseXORMapped(val, txid)
		case 0x0001:
			return parseMapped(val)
		}
		i += 4 + alen + (4-alen%4)%4
	}
	return stunMapping{}, errors.New("响应缺少映射地址")
}

func parseXORMapped(v []byte, txid [12]byte) (stunMapping, error) {
	if len(v) < 8 {
		return stunMapping{}, errors.New("XOR-MAPPED-ADDRESS 过短")
	}
	port := int(binary.BigEndian.Uint16(v[2:4]) ^ uint16(stunMagicCookie>>16))
	switch v[1] {
	case 0x01:
		ip := make(net.IP, 4)
		var magic [4]byte
		binary.BigEndian.PutUint32(magic[:], stunMagicCookie)
		for i := 0; i < 4; i++ {
			ip[i] = v[4+i] ^ magic[i]
		}
		return stunMapping{ip: ip, port: port}, nil
	case 0x02:
		if len(v) < 20 {
			return stunMapping{}, errors.New("IPv6 映射地址过短")
		}
		var key [16]byte
		binary.BigEndian.PutUint32(key[0:4], stunMagicCookie)
		copy(key[4:], txid[:])
		ip := make(net.IP, 16)
		for i := 0; i < 16; i++ {
			ip[i] = v[4+i] ^ key[i]
		}
		return stunMapping{ip: ip, port: port}, nil
	}
	return stunMapping{}, errors.New("未知地址族")
}

func parseMapped(v []byte) (stunMapping, error) {
	if len(v) < 8 {
		return stunMapping{}, errors.New("MAPPED-ADDRESS 过短")
	}
	port := int(binary.BigEndian.Uint16(v[2:4]))
	switch v[1] {
	case 0x01:
		return stunMapping{ip: net.IP(append([]byte(nil), v[4:8]...)), port: port}, nil
	case 0x02:
		if len(v) < 20 {
			return stunMapping{}, errors.New("IPv6 映射地址过短")
		}
		return stunMapping{ip: net.IP(append([]byte(nil), v[4:20]...)), port: port}, nil
	}
	return stunMapping{}, errors.New("未知地址族")
}

// classifyNAT 根据本地地址与各 STUN 服务器看到的映射判断 NAT 类型。
// 映射地址与本地一致为无 NAT；不同服务器看到相同的出口 IP:端口为锥形，
// 出口端口发生变化（地址/端口相关映射）统一视为对称 NAT。
func classifyNAT(local net.IP, mappings []stunMapping, distinctServers int) (bool, string) {
	if len(mappings) == 0 || local == nil {
		return false, "unknown"
	}
	if mappings[0].ip.Equal(local) {
		return false, "none"
	}
	if len(mappings) < 2 || distinctServers < 2 {
		return true, "unknown"
	}
	for _, m := range mappings[1:] {
		if !m.ip.Equal(mappings[0].ip) || m.port != mappings[0].port {
			return true, "symmetric"
		}
	}
	return true, "cone"
}
