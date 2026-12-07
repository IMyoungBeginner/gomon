// 健康接口测试：验证 /api/health 在已就绪时返回 200 与评分，
// 未完成首轮采样时返回 503，且 checks 不为 null。
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gomon/internal/model"
)

type healthSource struct {
	stubSource
	rep model.HealthReport
}

func (h healthSource) Health() model.HealthReport { return h.rep }

func TestHealthEndpoint(t *testing.T) {
	cases := []struct {
		name      string
		rep       model.HealthReport
		wantCode  int
		wantScore int
	}{
		{
			name:      "就绪",
			rep:       model.HealthReport{Ready: true, Score: 86, Checks: []model.HealthCheck{}},
			wantCode:  http.StatusOK,
			wantScore: 86,
		},
		{
			name:      "未就绪",
			rep:       model.HealthReport{Ready: false, Grade: "unknown", Checks: []model.HealthCheck{}},
			wantCode:  http.StatusServiceUnavailable,
			wantScore: 0,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, err := New(testConfig(false), healthSource{rep: c.rep}, nil, nil)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ts := httptest.NewServer(srv.handler)
			defer ts.Close()

			resp, err := http.Get(ts.URL + "/api/health")
			if err != nil {
				t.Fatalf("GET /api/health: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != c.wantCode {
				t.Fatalf("状态码 = %d, want %d", resp.StatusCode, c.wantCode)
			}
			var got model.HealthReport
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatalf("解析响应: %v", err)
			}
			if got.Score != c.wantScore {
				t.Fatalf("评分 = %d, want %d", got.Score, c.wantScore)
			}
			if got.Checks == nil {
				t.Fatal("checks 不应为 null")
			}
		})
	}
}
