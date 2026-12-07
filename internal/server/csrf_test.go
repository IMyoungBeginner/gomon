// CSRF 与同源校验测试：覆盖 sameOrigin 的来源判定与 csrfOK 对自定义头的要求。
package server

import (
	"net/http/httptest"
	"testing"
)

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		site string
		want bool
	}{
		{"", true},
		{"same-origin", true},
		{"same-site", false},
		{"none", true},
		{"cross-site", false},
		{"Cross-Site", false},
	}
	for _, c := range cases {
		req := httptest.NewRequest("POST", "http://example.com/login", nil)
		if c.site != "" {
			req.Header.Set("Sec-Fetch-Site", c.site)
		}
		if got := sameOrigin(req); got != c.want {
			t.Errorf("Sec-Fetch-Site=%q: 得到 %v，期望 %v", c.site, got, c.want)
		}
	}
}

func TestSameOriginNullOrigin(t *testing.T) {
	req := httptest.NewRequest("POST", "http://example.com/login", nil)
	req.Header.Set("Origin", "null")
	if !sameOrigin(req) {
		t.Fatal("Origin: null 表示不透明来源，应放行")
	}
}

func TestCSRFOK(t *testing.T) {
	cases := []struct {
		name   string
		host   string
		header map[string]string
		want   bool
	}{
		{"缺少自定义头", "example.com", map[string]string{}, false},
		{"无来源头", "example.com", map[string]string{"X-Requested-With": "gomon"}, true},
		{"浏览器同源", "example.com", map[string]string{
			"X-Requested-With": "gomon", "Sec-Fetch-Site": "same-origin", "Origin": "http://other.example",
		}, true},
		{"Origin 同源", "example.com", map[string]string{
			"X-Requested-With": "gomon", "Origin": "http://example.com",
		}, true},
		{"Origin 不同源", "example.com", map[string]string{
			"X-Requested-With": "gomon", "Origin": "http://evil.example",
		}, false},
		{"代理改写 Host", "127.0.0.1:8082", map[string]string{
			"X-Requested-With": "gomon", "Origin": "http://panel.example", "X-Forwarded-Host": "panel.example",
		}, true},
	}
	for _, c := range cases {
		req := httptest.NewRequest("POST", "http://"+c.host+"/api/files/upload", nil)
		req.Host = c.host
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		if got := csrfOK(req); got != c.want {
			t.Errorf("%s: 得到 %v，期望 %v", c.name, got, c.want)
		}
	}
}
