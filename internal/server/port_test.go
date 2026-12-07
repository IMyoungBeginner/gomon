// 监听端口测试：验证端口被占用时自动向后改用空闲端口，
// 以及 EADDRINUSE 错误的正确识别。
package server

import (
	"net"
	"testing"
)

// TestListenFallsBackWhenPortBusy 验证端口被占用时会自动改用空闲端口。
func TestListenFallsBackWhenPortBusy(t *testing.T) {
	// 先占用一个端口，制造冲突。
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占用端口: %v", err)
	}
	defer blocker.Close()
	busyPort := blocker.Addr().(*net.TCPAddr).Port

	cfg := testConfig(false)
	cfg.Host = "127.0.0.1"
	cfg.Port = busyPort

	srv, err := New(cfg, &stubSource{}, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ln, addr, err := srv.Listen()
	if err != nil {
		t.Fatalf("端口冲突时应自动回退: %v", err)
	}
	defer ln.Close()

	if addr == cfg.ListenAddr() {
		t.Fatalf("实际地址仍是被占用的端口 %s", addr)
	}
	_, portStr, _ := net.SplitHostPort(addr)
	if portStr == "" {
		t.Fatalf("无法解析实际监听地址: %s", addr)
	}
	t.Logf("端口 %d 被占用时自动改用 %s", busyPort, addr)
}

// TestListenUsesConfiguredPort 验证端口空闲时直接使用配置端口。
func TestListenUsesConfiguredPort(t *testing.T) {
	cfg := testConfig(false)
	cfg.Host = "127.0.0.1"
	cfg.Port = 0 // 由内核分配，必然空闲

	srv, err := New(cfg, &stubSource{}, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ln, addr, err := srv.Listen()
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	if addr == "" {
		t.Fatal("实际监听地址不能为空")
	}
}

// TestIsAddrInUse 验证地址占用错误能被正确识别。
func TestIsAddrInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	l2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	defer l2.Close()

	l3, err := net.Listen("tcp", addr)
	if err == nil {
		l3.Close()
		t.Fatal("重复监听同一地址应当失败")
	}
	if !isAddrInUse(err) {
		t.Fatalf("错误 %v 应被识别为地址占用", err)
	}
}
