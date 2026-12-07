// 体检报告的文本渲染：把 model.HealthReport 与当前快照整理成人类可读的报告，
// 供 `gomon --diagnose` 在终端输出。
//
// 与评分逻辑分离：本文件只负责排版，不做任何加分或扣分判断。
package health

import (
	"fmt"
	"io"
	"strings"
	"time"

	"gomon/internal/model"
)

// WriteText 输出人类可读的体检报告。
func WriteText(w io.Writer, rep model.HealthReport, snap model.Snapshot, topCPU, topMem []model.Proc) {
	ts := rep.Ts
	if ts == 0 {
		ts = snap.Ts
	}
	fmt.Fprintf(w, "gomon 体检报告  %s\n", time.Unix(ts, 0).Format("2006-01-02 15:04:05"))
	if !rep.Ready {
		fmt.Fprintln(w, "无法读取系统指标，请确认在 Linux 主机上运行。")
		return
	}

	host := snap.Host
	osInfo := []string{host.OS, host.Kernel}
	fmt.Fprintf(w, "主机 %s · %s   运行 %s\n", orDash(host.Name), strings.Join(nonEmpty(osInfo), " · "), fmtDur(snap.Uptime))
	fmt.Fprintf(w, "健康分 %d/100  %s\n\n", rep.Score, rep.GradeText)

	abnormal := 0
	for _, c := range rep.Checks {
		if c.Level != LevelCrit && c.Level != LevelWarn && c.Level != LevelInfo {
			continue
		}
		abnormal++
		line := "[" + levelLabel(c.Level) + "] " + c.Title
		if c.Value != "" {
			line += " " + c.Value
		}
		fmt.Fprintln(w, line)
		if c.Detail != "" {
			fmt.Fprintf(w, "       %s\n", c.Detail)
		}
		if c.Advice != "" {
			fmt.Fprintf(w, "       建议：%s\n", c.Advice)
		}
	}
	if abnormal == 0 {
		fmt.Fprintln(w, "未发现明显异常。")
	}

	ok := 0
	for _, c := range rep.Checks {
		if c.Level == LevelOK {
			ok++
		}
	}
	fmt.Fprintf(w, "\n正常检查项 %d 项\n", ok)

	if len(topCPU) > 0 {
		fmt.Fprintf(w, "\nTop CPU: %s\n", procLine(topCPU, true))
	}
	if len(topMem) > 0 {
		fmt.Fprintf(w, "Top 内存: %s\n", procLine(topMem, false))
	}
}

func levelLabel(level string) string {
	switch level {
	case LevelCrit:
		return "严重"
	case LevelWarn:
		return "警告"
	case LevelInfo:
		return "提示"
	default:
		return "正常"
	}
}

func procLine(list []model.Proc, withCPU bool) string {
	parts := make([]string, 0, len(list))
	for _, p := range list {
		name := p.Name
		if name == "" {
			name = fmt.Sprintf("pid %d", p.PID)
		}
		if withCPU {
			parts = append(parts, fmt.Sprintf("%s %.1f%%", name, p.CPU))
		} else {
			parts = append(parts, fmt.Sprintf("%s %s", name, fmtBytes(p.RSS)))
		}
	}
	return strings.Join(parts, " · ")
}

func fmtDur(sec float64) string {
	s := int64(sec)
	if s < 0 {
		s = 0
	}
	d := s / 86400
	h := (s % 86400) / 3600
	m := (s % 3600) / 60
	if d > 0 {
		return fmt.Sprintf("%d 天 %d 小时", d, h)
	}
	if h > 0 {
		return fmt.Sprintf("%d 小时 %d 分", h, m)
	}
	return fmt.Sprintf("%d 分 %d 秒", m, s%60)
}

func orDash(v string) string {
	if v == "" {
		return "--"
	}
	return v
}

func nonEmpty(list []string) []string {
	out := list[:0]
	for _, s := range list {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
