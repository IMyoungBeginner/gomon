// Package probe 对配置的 http/tcp 目标做周期性可用性探测。
// 探测在独立 goroutine 中并发执行，结果以只读快照对外提供。
//
// HTTP 拨测同时统计响应延迟与 TLS 证书剩余天数；结果可被告警引擎消费（probe 规则）。
package probe

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"gomon/internal/config"
	"gomon/internal/model"
)

// Runner 持有拨测目标与最近一次结果。
type Runner struct {
	targets  []config.ProbeTarget
	interval time.Duration
	client   *http.Client

	mu      sync.Mutex
	results []model.ProbeResult
}

// New 创建拨测运行器；没有目标时不启动任何轮询。
func New(cfg config.ProbeRule) *Runner {
	return &Runner{
		targets:  cfg.Targets,
		interval: time.Duration(cfg.Interval) * time.Second,
		client: &http.Client{
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
				DisableKeepAlives: true,
				Proxy:             http.ProxyFromEnvironment,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
		results: make([]model.ProbeResult, 0, len(cfg.Targets)),
	}
}

// Start 立即探测一轮，然后按配置间隔轮询，直到上下文取消。
func (r *Runner) Start(ctx context.Context) {
	if len(r.targets) == 0 {
		return
	}
	go func() {
		r.checkAll()
		tick := time.NewTicker(r.interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				r.checkAll()
			}
		}
	}()
}

// Results 返回最近一轮结果副本，顺序与配置一致。
func (r *Runner) Results() model.ProbeList {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]model.ProbeResult, len(r.results))
	copy(items, r.results)
	return model.ProbeList{Ts: time.Now().Unix(), Items: items}
}

func (r *Runner) checkAll() {
	out := make([]model.ProbeResult, len(r.targets))
	var wg sync.WaitGroup
	for i := range r.targets {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out[i] = r.check(r.targets[i])
		}(i)
	}
	wg.Wait()

	r.mu.Lock()
	r.results = out
	r.mu.Unlock()
}

func (r *Runner) check(t config.ProbeTarget) model.ProbeResult {
	res := model.ProbeResult{Name: t.Name, Type: t.Type, Target: t.Target, Ts: time.Now().Unix()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(t.Timeout)*time.Second)
	defer cancel()

	start := time.Now()
	if t.Type == "tcp" {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", t.Target)
		res.LatencyMs = millisSince(start)
		if err != nil {
			res.Error = err.Error()
			return res
		}
		_ = conn.Close()
		res.OK = true
		return res
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Target, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", "gomon-probe")
	resp, err := r.client.Do(req)
	res.LatencyMs = millisSince(start)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()

	res.Status = resp.StatusCode
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		res.CertDays = int(time.Until(resp.TLS.PeerCertificates[0].NotAfter).Hours() / 24)
	}
	if t.ExpectStatus > 0 {
		res.OK = resp.StatusCode == t.ExpectStatus
	} else {
		res.OK = resp.StatusCode >= 200 && resp.StatusCode < 400
	}
	if !res.OK {
		res.Error = "状态码 " + strconv.Itoa(resp.StatusCode)
	}
	return res
}

func millisSince(start time.Time) float64 {
	return float64(time.Since(start).Microseconds()) / 1000
}
