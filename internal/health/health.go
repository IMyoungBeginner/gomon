// Package health 基于系统快照计算健康分与异常项，供 CLI 体检与 HTTP 接口共用。
//
// 评分规则只允许写在本包：先按类别累加扣分（每个类别有封顶上限 categoryCaps），
// 再把总分 clamp 到 0-100。检查级别分为 ok / info / warn / crit，其中 info 只提示不扣分，
// 只有 warn 与 crit 计入 issues。
//
// 调用方：采集器缓存结果为 model.HealthReport 供 HTTP 暴露，`gomon --diagnose` 也复用本包，
// 前端与 main 中不得另写评分逻辑。
package health

import (
	"fmt"
	"sort"
	"strings"

	"gomon/internal/model"
)

// 检查级别。
const (
	LevelOK   = "ok"
	LevelInfo = "info"
	LevelWarn = "warn"
	LevelCrit = "crit"
)

// 各类指标的扣分上限，合计 100。
var categoryCaps = map[string]int{
	"cpu":     20,
	"mem":     20,
	"disk":    30,
	"inode":   10,
	"load":    10,
	"net":     5,
	"service": 5,
	"proc":    10,
}

// Evaluate 计算健康报告。prev 用于网卡错误/丢包的增量，首次采样传零值即可。
// procs 为当前进程列表，用于识别疑似卡死或死锁的进程。
func Evaluate(cur model.Snapshot, services []model.Service, procs []model.Proc, prev model.Snapshot) model.HealthReport {
	rep := model.HealthReport{Ts: cur.Ts, Checks: []model.HealthCheck{}}
	if cur.Ts == 0 || cur.Mem.Total == 0 {
		rep.Grade, rep.GradeText = "unknown", "评估中"
		return rep
	}
	rep.Ready = true

	b := &builder{used: map[string]int{}}
	b.cpu(cur)
	b.memory(cur)
	b.disk(cur)
	b.load(cur)
	b.network(cur, prev)
	b.services(services)
	b.processes(procs)
	rep.Checks = b.checks

	score := 100
	for _, n := range b.used {
		score -= n
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	rep.Score = score
	rep.Grade, rep.GradeText = gradeForScore(score)

	// 严重项优先，便于 CLI 与首页直接截取前几条。
	sort.SliceStable(rep.Checks, func(i, j int) bool {
		return levelRank(rep.Checks[i].Level) < levelRank(rep.Checks[j].Level)
	})
	for _, c := range rep.Checks {
		if c.Level == LevelWarn || c.Level == LevelCrit {
			rep.Issues++
		}
	}
	return rep
}

// ExitCode 按最高异常级别返回退出码：crit=2、warn=1、其余=0；未就绪视为无法评估，返回 2。
func ExitCode(rep model.HealthReport) int {
	if !rep.Ready {
		return 2
	}
	code := 0
	for _, c := range rep.Checks {
		if c.Level == LevelCrit {
			return 2
		}
		if c.Level == LevelWarn {
			code = 1
		}
	}
	return code
}

type builder struct {
	checks []model.HealthCheck
	used   map[string]int
}

func (b *builder) add(id, title, level, value, detail, advice string) {
	b.checks = append(b.checks, model.HealthCheck{
		ID: id, Title: title, Level: level, Value: value, Detail: detail, Advice: advice,
	})
}

// charge 在分类上限内扣分，超出部分忽略。
func (b *builder) charge(category string, n int) {
	cap := categoryCaps[category]
	remain := cap - b.used[category]
	if remain <= 0 {
		return
	}
	if n > remain {
		n = remain
	}
	b.used[category] += n
}

func (b *builder) cpu(s model.Snapshot) {
	v := clampPct(s.CPU.Pct)
	value := fmtPct(v)
	switch {
	case v >= 95:
		b.add("cpu", "CPU 使用率", LevelCrit, value, fmt.Sprintf("当前 %s，接近饱和", value),
			"检查 CPU 占用最高的进程，必要时限制服务或扩容")
		b.charge("cpu", 20)
	case v >= 85:
		b.add("cpu", "CPU 使用率", LevelWarn, value, fmt.Sprintf("当前 %s，持续偏高", value),
			"检查 CPU 占用最高的进程，确认是否存在异常循环")
		b.charge("cpu", 10)
	case v >= 70:
		b.add("cpu", "CPU 使用率", LevelInfo, value, fmt.Sprintf("当前 %s", value), "")
	default:
		b.add("cpu", "CPU 使用率", LevelOK, value, "", "")
	}
}

func (b *builder) memory(s model.Snapshot) {
	v := clampPct(s.Mem.Pct)
	value := fmtPct(v)
	detail := fmt.Sprintf("已用 %s / %s", fmtBytes(s.Mem.Used), fmtBytes(s.Mem.Total))
	switch {
	case v >= 95:
		b.add("mem", "内存使用率", LevelCrit, value, detail, "定位内存占用最高的进程，或扩容内存")
		b.charge("mem", 20)
	case v >= 85:
		b.add("mem", "内存使用率", LevelWarn, value, detail, "检查是否有进程内存持续增长")
		b.charge("mem", 10)
	case v >= 70:
		b.add("mem", "内存使用率", LevelInfo, value, detail, "")
	default:
		b.add("mem", "内存使用率", LevelOK, value, detail, "")
	}

	if s.Mem.SwapTotal == 0 {
		return
	}
	sp := clampPct(s.Mem.SwapPct)
	sval := fmtPct(sp)
	sdetail := fmt.Sprintf("已用 %s / %s", fmtBytes(s.Mem.SwapUsed), fmtBytes(s.Mem.SwapTotal))
	switch {
	case sp >= 80:
		b.add("swap", "Swap 使用率", LevelWarn, sval, sdetail, "内存可能不足，检查占用内存的进程")
		b.charge("mem", 5)
	case sp >= 50:
		b.add("swap", "Swap 使用率", LevelInfo, sval, sdetail, "")
	default:
		b.add("swap", "Swap 使用率", LevelOK, sval, sdetail, "")
	}
}

func (b *builder) disk(s model.Snapshot) {
	if len(s.Disks) == 0 {
		b.add("disk", "磁盘", LevelInfo, "", "未发现可监控的块设备", "")
		return
	}

	var worst model.Disk
	for i, d := range s.Disks {
		if i == 0 || d.Pct > worst.Pct {
			worst = d
		}
	}
	value := fmtPct(clampPct(worst.Pct))
	detail := fmt.Sprintf("%s（%s）已用 %s / %s", worst.Mount, worst.Device, fmtBytes(worst.Used), fmtBytes(worst.Total))
	switch {
	case worst.Pct >= 95:
		b.add("disk", "磁盘使用率", LevelCrit, value, detail, "清理日志、临时文件或扩容磁盘")
		b.charge("disk", 30)
	case worst.Pct >= 85:
		b.add("disk", "磁盘使用率", LevelWarn, value, detail, "清理日志、临时文件，或规划扩容")
		b.charge("disk", 15)
	case worst.Pct >= 70:
		b.add("disk", "磁盘使用率", LevelInfo, value, detail, "")
	default:
		b.add("disk", "磁盘使用率", LevelOK, value, detail, "")
	}

	var inodeWorst model.Disk
	for i, d := range s.Disks {
		if i == 0 || d.InodePct > inodeWorst.InodePct {
			inodeWorst = d
		}
	}
	if inodeWorst.InodePct > 0 {
		ivalue := fmtPct(clampPct(inodeWorst.InodePct))
		idetail := fmt.Sprintf("%s 已用 inode %d / %d", inodeWorst.Mount, inodeWorst.InodeUse, inodeWorst.Inodes)
		switch {
		case inodeWorst.InodePct >= 95:
			b.add("inode", "Inode 使用率", LevelCrit, ivalue, idetail, "清理大量小文件，尤其是缓存与邮件队列")
			b.charge("inode", 10)
		case inodeWorst.InodePct >= 85:
			b.add("inode", "Inode 使用率", LevelWarn, ivalue, idetail, "检查是否有大量小文件堆积")
			b.charge("inode", 5)
		default:
			b.add("inode", "Inode 使用率", LevelOK, ivalue, idetail, "")
		}
	}

	var ioWorst model.Disk
	for i, d := range s.Disks {
		if i == 0 || d.Util > ioWorst.Util {
			ioWorst = d
		}
	}
	if ioWorst.Util > 0 {
		uvalue := fmtPct(clampPct(ioWorst.Util))
		udetail := fmt.Sprintf("%s 设备繁忙度", ioWorst.Mount)
		switch {
		case ioWorst.Util >= 95:
			b.add("diskio", "磁盘繁忙度", LevelWarn, uvalue, udetail, "检查是否存在大量随机读写或磁盘故障")
			b.charge("disk", 5)
		case ioWorst.Util >= 80:
			b.add("diskio", "磁盘繁忙度", LevelInfo, uvalue, udetail, "")
		default:
			b.add("diskio", "磁盘繁忙度", LevelOK, uvalue, udetail, "")
		}
	}
}

func (b *builder) load(s model.Snapshot) {
	cores := s.Host.Cores
	if cores <= 0 {
		cores = len(s.CPU.Cores)
	}
	if cores <= 0 {
		cores = 1
	}
	load1 := s.Load[0]
	ratio := load1 / float64(cores)
	value := fmt.Sprintf("%.2f", load1)
	detail := fmt.Sprintf("1 分钟负载 %.2f / %d 核", load1, cores)
	switch {
	case ratio >= 2.0:
		b.add("load", "系统负载", LevelCrit, value, detail, "排查 CPU 密集或 IO 阻塞的进程")
		b.charge("load", 10)
	case ratio >= 1.5:
		b.add("load", "系统负载", LevelWarn, value, detail, "排查 CPU 密集或 IO 阻塞的进程")
		b.charge("load", 5)
	case ratio >= 1.0:
		b.add("load", "系统负载", LevelInfo, value, detail, "")
	default:
		b.add("load", "系统负载", LevelOK, value, detail, "")
	}
}

func (b *builder) network(cur, prev model.Snapshot) {
	names := make([]string, 0, len(cur.Net.Ifaces))
	for name, iface := range cur.Net.Ifaces {
		if iface.Excluded || name == "lo" || isVirtualIface(name) {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		b.add("net", "网卡", LevelInfo, "", "未发现可用网卡", "")
		return
	}
	sort.Strings(names)

	var down []string
	var errDelta uint64
	baseline := prev.Ts > 0
	reset := false
	for _, name := range names {
		iface := cur.Net.Ifaces[name]
		if iface.State == "down" {
			down = append(down, name)
		}
		if !baseline {
			continue
		}
		p, ok := prev.Net.Ifaces[name]
		if !ok {
			reset = true
			continue
		}
		curSum := iface.RxErr + iface.TxErr + iface.RxDrop + iface.TxDrop
		prevSum := p.RxErr + p.TxErr + p.RxDrop + p.TxDrop
		if curSum < prevSum {
			reset = true
			continue
		}
		errDelta += curSum - prevSum
	}

	if len(down) > 0 {
		b.add("net_down", "网卡断开", LevelWarn, strings.Join(down, ", "), "以下网卡处于 down 状态", "检查网线、无线连接或网卡配置")
		b.charge("net", 5)
	}
	switch {
	case !baseline:
		b.add("net_err", "网卡错误/丢包", LevelInfo, "", "首次采样，等待基线", "")
	case reset:
		b.add("net_err", "网卡错误/丢包", LevelInfo, "", "错误计数回退，等待下一个基线", "")
	case errDelta > 0:
		b.add("net_err", "网卡错误/丢包", LevelWarn, fmt.Sprintf("%d 个", errDelta), "采样间隔内新增错误或丢包", "检查链路质量、驱动或流量是否过大")
		b.charge("net", 3)
	default:
		b.add("net_err", "网卡错误/丢包", LevelOK, "0 个", "", "")
	}
}

func (b *builder) services(list []model.Service) {
	if len(list) == 0 {
		b.add("service", "服务状态", LevelInfo, "", "未配置 services，跳过服务检查", "")
		return
	}
	var failed, inactive []string
	active := 0
	for _, svc := range list {
		switch svc.Active {
		case "active":
			active++
		case "failed":
			failed = append(failed, svc.Name)
		default:
			inactive = append(inactive, svc.Name)
		}
	}
	if len(failed) > 0 {
		sort.Strings(failed)
		b.add("service", "服务异常", LevelWarn, fmt.Sprintf("%d 个", len(failed)), strings.Join(failed, ", "),
			"使用 systemctl status <unit> 查看失败原因")
		b.charge("service", 5)
	}
	if len(inactive) > 0 {
		sort.Strings(inactive)
		b.add("service_inactive", "服务未运行", LevelInfo, fmt.Sprintf("%d 个", len(inactive)), strings.Join(inactive, ", "), "")
	}
	if len(failed) == 0 && len(inactive) == 0 {
		b.add("service", "服务状态", LevelOK, fmt.Sprintf("%d/%d 运行中", active, len(list)), "", "")
	}
}

func (b *builder) processes(list []model.Proc) {
	var stuck []string
	for _, p := range list {
		if !p.Stuck {
			continue
		}
		reason := p.StuckReason
		if reason == "" {
			reason = "长时间处于不可中断睡眠"
		}
		stuck = append(stuck, fmt.Sprintf("%s(%d) %s", p.Name, p.PID, reason))
	}
	if len(stuck) == 0 {
		b.add("proc_stuck", "进程状态", LevelOK, "", "未发现疑似卡死的进程", "")
		return
	}
	sort.Strings(stuck)
	value := fmt.Sprintf("%d 个", len(stuck))
	detail := strings.Join(stuck, "；")
	if len(detail) > 240 {
		detail = detail[:240] + "..."
	}
	level := LevelWarn
	if len(stuck) >= 2 {
		// 多个进程同时卡死，更可能是互等导致的死锁。
		level = LevelCrit
	}
	b.add("proc_stuck", "疑似卡死/死锁进程", level, value, detail,
		"查看进程等待点与线程栈；确认互等关系后再决定是否终止")
	if level == LevelCrit {
		b.charge("proc", 10)
	} else {
		b.charge("proc", 5)
	}
}

func gradeForScore(score int) (string, string) {
	switch {
	case score >= 90:
		return "healthy", "健康"
	case score >= 75:
		return "notice", "注意"
	case score >= 60:
		return "risk", "风险"
	default:
		return "critical", "严重"
	}
}

// isVirtualIface 过滤默认关闭的虚拟网桥/容器网卡，避免误报“网卡断开”。
func isVirtualIface(name string) bool {
	for _, prefix := range []string{"docker", "virbr", "veth", "br-", "vmnet", "lxcbr", "cni", "flannel", "kube", "vxlan"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func levelRank(level string) int {
	switch level {
	case LevelCrit:
		return 0
	case LevelWarn:
		return 1
	case LevelInfo:
		return 2
	default:
		return 3
	}
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func fmtPct(v float64) string {
	return fmt.Sprintf("%.1f%%", v)
}

func fmtBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
