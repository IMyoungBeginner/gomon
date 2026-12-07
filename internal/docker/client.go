// Package docker 通过 Docker Engine API（unix socket）只读查询并控制本机容器，
// 仅依赖标准库，不引入 Docker SDK。
//
// 客户端负责 HTTP over unix socket 的底层细节：首次请求经 /version 协商 API 版本前缀，
// 响应体有大小上限（bodyLimit）。
package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// bodyLimit 限制单次响应读取上限，避免异常响应占满内存。
const bodyLimit = 8 << 20

// APIError 表示 Docker 守护进程返回的非 2xx 响应。
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Docker 返回 %d: %s", e.Status, e.Message)
}

// Client 是直连 unix socket 的 Docker API 客户端，首次使用时协商接口版本。
type Client struct {
	hc *http.Client

	mu    sync.Mutex
	ver   string
	tried bool
}

// NewClient 创建连接指定 socket 的客户端。
func NewClient(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 3 * time.Second}
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
		DisableCompression: true,
	}
	return &Client{
		hc: &http.Client{Transport: tr, Timeout: 30 * time.Second},
	}
}

// apiPrefix 返回接口版本前缀；协商失败时退化为无版本路径。
func (c *Client) apiPrefix() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.tried {
		c.tried = true
		if v, err := c.negotiate(); err == nil {
			c.ver = v
		}
	}
	if c.ver == "" {
		return ""
	}
	return "/v" + c.ver
}

func (c *Client) negotiate() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("版本协商失败: %d", resp.StatusCode)
	}
	var v struct {
		ApiVersion string `json:"ApiVersion"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&v); err != nil {
		return "", err
	}
	if !validVersion(v.ApiVersion) {
		return "", fmt.Errorf("无效接口版本 %q", v.ApiVersion)
	}
	return v.ApiVersion, nil
}

// validVersion 只接受 “主版本.次版本” 形式的版本号，防止拼进 URL 产生歧义。
func validVersion(s string) bool {
	if s == "" || len(s) > 16 {
		return false
	}
	dots := 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r == '.':
			dots++
		default:
			return false
		}
	}
	return dots == 1
}

// do 发起请求并返回响应体；非 2xx 时转为 APIError。
func (c *Client) do(ctx context.Context, method, path string) ([]byte, error) {
	url := "http://docker" + c.apiPrefix() + path
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Docker 失败: %w", err)
	}
	return readResponse(resp)
}

// readResponse 读取响应体，非 2xx 时转为 APIError。
func readResponse(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, nil
	}
	return nil, &APIError{Status: resp.StatusCode, Message: errorMessage(body)}
}

// errorMessage 解析 Docker 的 {"message": "..."} 错误体，失败时截断原文。
func errorMessage(b []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) == nil && e.Message != "" {
		return e.Message
	}
	s := strings.TrimSpace(string(b))
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120])
	}
	if s == "" {
		return "未知错误"
	}
	return s
}
