// Package alert 按配置规则评估指标快照，生成告警事件并按需推送 webhook。
// 评估在采集 goroutine 内同步完成，只做内存计算；网络通知异步发送，不阻塞采样。
//
// 规则支持持续时长（持续越限才触发）与冷却时间（避免重复轰炸），
// 状态保存在 Engine 内部，最近事件以环形缓冲保留供面板展示。
package alert

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"gomon/internal/config"
	"gomon/internal/model"
)

type ruleState struct {
	value      float64
	trueSince  time.Time
	firing     bool
	lastNotify time.Time
}

type notification struct {
	rule  config.AlertRule
	state string
	value float64
	ts    time.Time
}

// Engine 持有规则、触发状态与最近事件环形历史。
type Engine struct {
	rules   []config.AlertRule
	webhook config.AlertWebhook
	history int
	client  *http.Client
	now     func() time.Time

	mu     sync.Mutex
	states []ruleState
	events []model.AlertEvent
}

// New 创建告警引擎，rules 为空时只返回空状态，不做任何评估。
func New(rules []config.AlertRule, webhook config.AlertWebhook, history int) *Engine {
	if history <= 0 {
		history = 200
	}
	return &Engine{
		rules:   rules,
		webhook: webhook,
		history: history,
		client:  &http.Client{Timeout: 5 * time.Second},
		now:     time.Now,
		states:  make([]ruleState, len(rules)),
		events:  make([]model.AlertEvent, 0, history),
	}
}

// Evaluate 用最新指标快照更新非拨测规则。
func (e *Engine) Evaluate(s model.Snapshot) {
	if e == nil || len(e.rules) == 0 {
		return
	}
	vals := make([]float64, len(e.rules))
	oks := make([]bool, len(e.rules))
	for i := range e.rules {
		if e.rules[i].Metric == "probe" {
			continue
		}
		vals[i], oks[i] = metricValue(&e.rules[i], s)
	}
	e.apply(vals, oks)
}

// EvaluateProbes 用最近一次拨测结果更新 probe 规则，失败记为 1，成功记为 0。
func (e *Engine) EvaluateProbes(list model.ProbeList) {
	if e == nil || len(e.rules) == 0 {
		return
	}
	byName := make(map[string]model.ProbeResult, len(list.Items))
	for _, p := range list.Items {
		byName[p.Name] = p
	}
	vals := make([]float64, len(e.rules))
	oks := make([]bool, len(e.rules))
	for i := range e.rules {
		r := &e.rules[i]
		if r.Metric != "probe" {
			continue
		}
		p, ok := byName[r.Probe]
		if !ok {
			continue
		}
		oks[i] = true
		if !p.OK {
			vals[i] = 1
		}
	}
	e.apply(vals, oks)
}

// apply 根据规则当前值更新状态，状态跃迁时记录事件并通知。
func (e *Engine) apply(vals []float64, oks []bool) {
	now := e.now()
	var notes []notification

	e.mu.Lock()
	for i := range e.rules {
		if !oks[i] {
			continue
		}
		r := &e.rules[i]
		v := vals[i]
		st := &e.states[i]
		st.value = v

		if compare(v, r.Op, r.Threshold) {
			if st.trueSince.IsZero() {
				st.trueSince = now
			}
			if !st.firing && now.Sub(st.trueSince) >= time.Duration(r.For)*time.Second {
				st.firing = true
				st.lastNotify = now
				e.addEventLocked(r, "firing", v, now)
				notes = append(notes, notification{rule: *r, state: "firing", value: v, ts: now})
			} else if st.firing && r.Cooldown > 0 &&
				now.Sub(st.lastNotify) >= time.Duration(r.Cooldown)*time.Second {
				st.lastNotify = now
				notes = append(notes, notification{rule: *r, state: "firing", value: v, ts: now})
			}
			continue
		}

		st.trueSince = time.Time{}
		if st.firing {
			st.firing = false
			st.lastNotify = now
			e.addEventLocked(r, "resolved", v, now)
			notes = append(notes, notification{rule: *r, state: "resolved", value: v, ts: now})
		}
	}
	e.mu.Unlock()

	for _, n := range notes {
		e.send(n)
	}
}

func (e *Engine) addEventLocked(r *config.AlertRule, state string, v float64, now time.Time) {
	ev := model.AlertEvent{
		Ts:        now.Unix(),
		Rule:      r.Name,
		Severity:  r.Severity,
		State:     state,
		Value:     round1(v),
		Threshold: r.Threshold,
		Message:   buildMessage(r, state, v),
	}
	e.events = append([]model.AlertEvent{ev}, e.events...)
	if len(e.events) > e.history {
		e.events = e.events[:e.history]
	}
}

// State 返回当前规则状态与最近事件的副本。
func (e *Engine) State() model.AlertState {
	if e == nil {
		return model.AlertState{Rules: []model.AlertRuleStatus{}, Events: []model.AlertEvent{}}
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	out := model.AlertState{
		Ts:      e.now().Unix(),
		Webhook: e.webhook.URL != "",
		Rules:   make([]model.AlertRuleStatus, 0, len(e.rules)),
		Events:  make([]model.AlertEvent, len(e.events)),
	}
	copy(out.Events, e.events)
	for i, r := range e.rules {
		st := e.states[i]
		item := model.AlertRuleStatus{
			Name:      r.Name,
			Metric:    r.Metric,
			Severity:  r.Severity,
			Op:        r.Op,
			Threshold: r.Threshold,
			Value:     round1(st.value),
			Firing:    st.firing,
		}
		if !st.trueSince.IsZero() {
			item.Since = st.trueSince.Unix()
		}
		if st.firing {
			out.Firing++
		}
		out.Rules = append(out.Rules, item)
	}
	return out
}

func (e *Engine) send(n notification) {
	if e.webhook.URL == "" {
		return
	}
	msg := buildMessage(&n.rule, n.state, n.value)

	var body []byte
	if e.webhook.Type == "feishu" {
		body, _ = json.Marshal(map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": msg},
		})
	} else {
		body, _ = json.Marshal(map[string]any{
			"text":      msg,
			"rule":      n.rule.Name,
			"metric":    n.rule.Metric,
			"state":     n.state,
			"value":     n.value,
			"threshold": n.rule.Threshold,
			"severity":  n.rule.Severity,
			"time":      n.ts.Format(time.RFC3339),
		})
	}

	url := e.webhook.URL
	go func() {
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			log.Printf("告警通知构造失败: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := e.client.Do(req)
		if err != nil {
			log.Printf("告警通知发送失败: %v", err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Printf("告警通知返回异常状态: %s", resp.Status)
		}
	}()
}

func metricValue(r *config.AlertRule, s model.Snapshot) (float64, bool) {
	switch r.Metric {
	case "cpu":
		return s.CPU.Pct, true
	case "mem":
		return s.Mem.Pct, true
	case "load":
		return s.Load[0], true
	case "disk":
		if len(s.Disks) == 0 {
			return 0, false
		}
		if r.Mount == "" {
			max := s.Disks[0].Pct
			for _, d := range s.Disks[1:] {
				if d.Pct > max {
					max = d.Pct
				}
			}
			return max, true
		}
		for _, d := range s.Disks {
			if d.Mount == r.Mount {
				return d.Pct, true
			}
		}
		return 0, false
	}
	return 0, false
}

func compare(v float64, op string, threshold float64) bool {
	switch op {
	case ">":
		return v > threshold
	case ">=":
		return v >= threshold
	case "<":
		return v < threshold
	case "<=":
		return v <= threshold
	}
	return false
}

func buildMessage(r *config.AlertRule, state string, v float64) string {
	if r.Metric == "probe" {
		if state == "resolved" {
			return fmt.Sprintf("[gomon] 恢复：%s 拨测已恢复正常", r.Name)
		}
		return fmt.Sprintf("[gomon] 告警：%s 拨测失败", r.Name)
	}
	unit := "%"
	if r.Metric == "load" {
		unit = ""
	}
	if state == "resolved" {
		return fmt.Sprintf("[gomon] 恢复：%s = %.1f%s，告警条件已解除（阈值 %s %.1f%s）",
			r.Name, v, unit, r.Op, r.Threshold, unit)
	}
	return fmt.Sprintf("[gomon] 告警：%s = %.1f%s，触发条件 %s %.1f%s（%s）",
		r.Name, v, unit, r.Op, r.Threshold, unit, r.Severity)
}

func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}
