// 导出接口层：/api/metrics 输出 Prometheus 文本格式的指标，
// /api/export 按类型（进程、趋势等）导出 CSV 供表格工具使用。
package server

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// handleMetrics 以 Prometheus 文本格式暴露当前快照，便于接入 Grafana 等外部系统。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	snap := s.src.Snapshot()
	var b strings.Builder

	b.WriteString("# HELP gomon_up 采集器是否正常\n# TYPE gomon_up gauge\ngomon_up 1\n")
	if snap.Ts > 0 {
		fmt.Fprintf(&b, "# TYPE gomon_cpu_usage_percent gauge\ngomon_cpu_usage_percent %.1f\n", snap.CPU.Pct)
		for i, v := range snap.CPU.Cores {
			fmt.Fprintf(&b, "gomon_cpu_core_usage_percent{core=\"%d\"} %.1f\n", i, v)
		}
		fmt.Fprintf(&b, "# TYPE gomon_memory_usage_percent gauge\ngomon_memory_usage_percent %.1f\n", snap.Mem.Pct)
		fmt.Fprintf(&b, "gomon_memory_total_bytes %d\n", snap.Mem.Total)
		fmt.Fprintf(&b, "gomon_memory_used_bytes %d\n", snap.Mem.Used)
		fmt.Fprintf(&b, "gomon_memory_available_bytes %d\n", snap.Mem.Available)
		fmt.Fprintf(&b, "gomon_swap_total_bytes %d\n", snap.Mem.SwapTotal)
		fmt.Fprintf(&b, "gomon_swap_used_bytes %d\n", snap.Mem.SwapUsed)
		fmt.Fprintf(&b, "# TYPE gomon_load1 gauge\ngomon_load1 %.2f\ngomon_load5 %.2f\ngomon_load15 %.2f\n",
			snap.Load[0], snap.Load[1], snap.Load[2])
		fmt.Fprintf(&b, "gomon_uptime_seconds %.0f\n", snap.Uptime)
		fmt.Fprintf(&b, "gomon_threads %d\n", snap.Tasks.Total)

		b.WriteString("# TYPE gomon_disk_used_bytes gauge\n")
		for _, d := range snap.Disks {
			labels := fmt.Sprintf("{mount=%s,device=%s,fstype=%s}", promQuote(d.Mount), promQuote(d.Device), promQuote(d.FSType))
			fmt.Fprintf(&b, "gomon_disk_used_bytes%s %d\n", labels, d.Used)
			fmt.Fprintf(&b, "gomon_disk_total_bytes%s %d\n", labels, d.Total)
			fmt.Fprintf(&b, "gomon_disk_usage_percent%s %.1f\n", labels, d.Pct)
			fmt.Fprintf(&b, "gomon_disk_inode_usage_percent%s %.1f\n", labels, d.InodePct)
			fmt.Fprintf(&b, "gomon_disk_read_bytes_per_second%s %.1f\n", labels, d.ReadRate)
			fmt.Fprintf(&b, "gomon_disk_write_bytes_per_second%s %.1f\n", labels, d.WriteRate)
			fmt.Fprintf(&b, "gomon_disk_utilization_percent%s %.1f\n", labels, d.Util)
		}

		b.WriteString("# TYPE gomon_network_receive_bytes_total counter\n")
		for name, n := range snap.Net.Ifaces {
			labels := fmt.Sprintf("{iface=%s}", promQuote(name))
			fmt.Fprintf(&b, "gomon_network_receive_bytes_total%s %d\n", labels, n.RxTotal)
			fmt.Fprintf(&b, "gomon_network_transmit_bytes_total%s %d\n", labels, n.TxTotal)
			fmt.Fprintf(&b, "gomon_network_receive_bytes_per_second%s %.1f\n", labels, n.RxRate)
			fmt.Fprintf(&b, "gomon_network_transmit_bytes_per_second%s %.1f\n", labels, n.TxRate)
			fmt.Fprintf(&b, "gomon_network_receive_errors_total%s %d\n", labels, n.RxErr)
			fmt.Fprintf(&b, "gomon_network_transmit_errors_total%s %d\n", labels, n.TxErr)
			fmt.Fprintf(&b, "gomon_network_receive_drops_total%s %d\n", labels, n.RxDrop)
			fmt.Fprintf(&b, "gomon_network_transmit_drops_total%s %d\n", labels, n.TxDrop)
		}
	}

	services := s.src.Services()
	if len(services.Items) > 0 {
		b.WriteString("# TYPE gomon_service_active gauge\n")
		for _, svc := range services.Items {
			v := 0
			if svc.Active == "active" {
				v = 1
			}
			fmt.Fprintf(&b, "gomon_service_active{unit=%s,state=%s} %d\n",
				promQuote(svc.Name), promQuote(svc.Sub), v)
		}
	}

	probes := s.src.Probes()
	if len(probes.Items) > 0 {
		b.WriteString("# TYPE gomon_probe_up gauge\n")
		for _, p := range probes.Items {
			v := 0
			if p.OK {
				v = 1
			}
			labels := fmt.Sprintf("{name=%s,type=%s}", promQuote(p.Name), promQuote(p.Type))
			fmt.Fprintf(&b, "gomon_probe_up%s %d\n", labels, v)
			fmt.Fprintf(&b, "gomon_probe_latency_seconds%s %.3f\n", labels, p.LatencyMs/1000)
		}
	}

	alerts := s.src.Alerts()
	fmt.Fprintf(&b, "# TYPE gomon_alerts_firing gauge\ngomon_alerts_firing %d\n", alerts.Firing)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

// handleExport 导出 CSV：type 支持 disks/procs/listeners/trend。
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind := q.Get("type")
	if kind == "" {
		kind = "procs"
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="gomon-`+kind+`.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("\ufeff")) // BOM，便于 Excel 正确识别 UTF-8

	cw := csv.NewWriter(w)
	defer cw.Flush()

	switch kind {
	case "disks":
		_ = cw.Write([]string{"设备", "挂载点", "文件系统", "总量", "已用", "可用", "使用率%", "inode使用率%", "读B/s", "写B/s", "繁忙%"})
		for _, d := range s.src.Snapshot().Disks {
			_ = cw.Write([]string{
				d.Device, d.Mount, d.FSType,
				strconv.FormatUint(d.Total, 10), strconv.FormatUint(d.Used, 10), strconv.FormatUint(d.Avail, 10),
				fmt.Sprintf("%.1f", d.Pct), fmt.Sprintf("%.1f", d.InodePct),
				fmt.Sprintf("%.1f", d.ReadRate), fmt.Sprintf("%.1f", d.WriteRate), fmt.Sprintf("%.1f", d.Util),
			})
		}
	case "listeners":
		_ = cw.Write([]string{"协议", "地址", "端口", "对外", "进程", "PID", "用户"})
		for _, l := range s.src.Net().Listeners {
			_ = cw.Write([]string{
				l.Proto, l.Addr, strconv.Itoa(l.Port), boolText(l.Exposed),
				l.Process, strconv.Itoa(l.PID), l.User,
			})
		}
	case "trend":
		minutes := 60
		if v := q.Get("minutes"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				minutes = n
			}
		}
		_ = cw.Write([]string{"时间", "CPU%", "内存%", "负载1", "接收B/s", "发送B/s"})
		for _, p := range s.src.History(minutes).Points {
			_ = cw.Write([]string{
				time.Unix(p.Ts, 0).Format("2006-01-02 15:04:05"),
				fmt.Sprintf("%.1f", p.CPU), fmt.Sprintf("%.1f", p.Mem), fmt.Sprintf("%.2f", p.Load),
				fmt.Sprintf("%.0f", p.Rx), fmt.Sprintf("%.0f", p.Tx),
			})
		}
	default:
		_ = cw.Write([]string{"PID", "用户", "名称", "CPU%", "内存%", "RSS", "线程", "状态", "命令行"})
		for _, p := range s.src.Procs("cpu", 300) {
			_ = cw.Write([]string{
				strconv.Itoa(p.PID), p.User, p.Name,
				fmt.Sprintf("%.1f", p.CPU), fmt.Sprintf("%.1f", p.Mem),
				strconv.FormatUint(p.RSS, 10), strconv.Itoa(p.Threads), p.State, p.Cmd,
			})
		}
	}
}

func boolText(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

// promQuote 生成 Prometheus 标签值，转义反斜杠、双引号与换行。
func promQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}
