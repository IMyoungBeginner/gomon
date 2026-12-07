// 进程列表采集：遍历 /proc/<pid>/stat 得到基础信息，用两次采样的 utime+stime 差值
// 计算各进程 CPU 占用率，并记录状态持续时长供卡死判定使用。
//
// CPU 百分比依赖差值，首轮采样无基线返回 0；进程列表整体写入 atomic.Value，
// 对外按 CPU / 内存 / 卡死优先排序查询。
package collect

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gomon/internal/model"
)

type parsedProc struct {
	model.Proc
	utime uint64
	stime uint64
}

type procSnapshot struct {
	Items []model.Proc
	Ts    int64
}

type procSampler struct {
	prevTicks map[int]uint64
	prevAt    time.Time
	// stateSince 记录每个 PID 上一次采样时的状态与该状态的起始时间，用于计算状态持续时长。
	stateSince map[int]stateMark
}

// stateMark 保存某次采样时进程的状态及其起始时刻。
type stateMark struct {
	state string
	since time.Time
}

// parseProcStat 解析 /proc/<pid>/stat。comm 字段可能包含空格与括号，必须用最后一个 ')' 切分。
func parseProcStat(raw []byte) (parsedProc, bool) {
	s := string(raw)
	open := strings.IndexByte(s, '(')
	close := strings.LastIndexByte(s, ')')
	if open < 0 || close <= open {
		return parsedProc{}, false
	}
	f := strings.Fields(s[close+1:])
	// f[0]=state(3) f[11]=utime(14) f[12]=stime(15) f[17]=num_threads(20) f[21]=rss(24)
	if len(f) < 22 {
		return parsedProc{}, false
	}
	p := parsedProc{}
	p.Name = s[open+1 : close]
	p.State = f[0]
	p.utime = parseUint(f[11])
	p.stime = parseUint(f[12])
	p.Threads = int(parseUint(f[17]))
	p.RSS = parseUint(f[21]) * pageSize
	return p, true
}

func (c *Collector) sampleProcs() {
	now := time.Now()
	s := &c.ps
	dt := 0.0
	if !s.prevAt.IsZero() {
		dt = now.Sub(s.prevAt).Seconds()
	}

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}

	// 读取全局锁等待关系，用于识别正在等锁的进程。
	lockWaiters := readLockWaiters()

	list := make([]model.Proc, 0, 256)
	ticks := make(map[int]uint64, len(entries))
	marks := make(map[int]stateMark, len(entries))

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		base := "/proc/" + e.Name()
		raw, err := os.ReadFile(base + "/stat")
		if err != nil {
			continue
		}
		pp, ok := parseProcStat(raw)
		if !ok {
			continue
		}
		pp.PID = pid

		t := pp.utime + pp.stime
		ticks[pid] = t
		if dt > 0 {
			if old, ok := s.prevTicks[pid]; ok && t > old {
				pp.CPU = round1(float64(t-old) / (clockTicks * dt) * 100)
			}
		}
		if c.memTotal > 0 {
			pp.Mem = round1(float64(pp.RSS) / float64(c.memTotal) * 100)
		}

		// 状态持续时长：状态变化时重新计时，连续同一状态则累加采样间隔。
		mark, ok := s.stateSince[pid]
		if !ok || mark.state != pp.State {
			mark = stateMark{state: pp.State, since: now}
		}
		marks[pid] = mark
		pp.StateSec = int64(now.Sub(mark.since).Seconds())
		if pp.StateSec < 0 {
			pp.StateSec = 0
		}

		// 内核等待点，用于区分「正常 IO 等待」与「卡在锁上」。
		pp.WaitChan = readWaitChan(base)

		if cmd, err := os.ReadFile(base + "/cmdline"); err == nil && len(cmd) > 0 {
			pp.Cmd = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
		} else {
			pp.Cmd = "[" + pp.Name + "]"
		}
		if len(pp.Cmd) > 160 {
			pp.Cmd = pp.Cmd[:160] + "..."
		}
		pp.User = userName(fileUID(base))

		verdict := judgeStuck(pp.State, pp.StateSec, pp.WaitChan)
		if verdict.Stuck {
			pp.Stuck = true
			pp.StuckReason = verdict.Reason
		}
		if lockWaiters[pid] {
			// 正在等待文件锁，比单纯的 D 状态更值得警惕。
			pp.Stuck = true
			if pp.StuckReason == "" {
				pp.StuckReason = "正在等待文件锁"
			}
		}

		list = append(list, pp.Proc)
	}

	s.prevTicks = ticks
	s.prevAt = now
	s.stateSince = marks

	sort.Slice(list, func(i, j int) bool { return list[i].CPU > list[j].CPU })
	if len(list) > 300 {
		list = list[:300]
	}
	c.procs.Store(procSnapshot{Items: list, Ts: now.Unix()})
	notifyEvent(&c.procEvents)
}

// currentProcs 返回当前进程快照的副本，供健康评估使用。
func (c *Collector) currentProcs() []model.Proc {
	v, _ := c.procs.Load().(procSnapshot)
	return v.Items
}

// Procs 返回排序后的进程副本，sortBy 支持 cpu/mem/pid/name/stuck。
func (c *Collector) Procs(sortBy string, limit int) []model.Proc {
	v, _ := c.procs.Load().(procSnapshot)
	items := make([]model.Proc, len(v.Items))
	copy(items, v.Items)

	switch sortBy {
	case "mem":
		sort.SliceStable(items, func(i, j int) bool { return items[i].Mem > items[j].Mem })
	case "pid":
		sort.SliceStable(items, func(i, j int) bool { return items[i].PID < items[j].PID })
	case "name":
		sort.SliceStable(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	case "stuck":
		// 疑似卡死的进程优先展示，其次按状态持续时长倒序，便于快速定位问题进程。
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].Stuck != items[j].Stuck {
				return items[i].Stuck
			}
			return items[i].StateSec > items[j].StateSec
		})
	default:
		sort.SliceStable(items, func(i, j int) bool { return items[i].CPU > items[j].CPU })
	}

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []model.Proc{}
	}
	return items
}
