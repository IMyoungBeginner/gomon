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

	list := make([]model.Proc, 0, 256)
	ticks := make(map[int]uint64, len(entries))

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

		if cmd, err := os.ReadFile(base + "/cmdline"); err == nil && len(cmd) > 0 {
			pp.Cmd = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
		} else {
			pp.Cmd = "[" + pp.Name + "]"
		}
		if len(pp.Cmd) > 160 {
			pp.Cmd = pp.Cmd[:160] + "..."
		}
		pp.User = userName(fileUID(base))
		list = append(list, pp.Proc)
	}

	s.prevTicks = ticks
	s.prevAt = now

	sort.Slice(list, func(i, j int) bool { return list[i].CPU > list[j].CPU })
	if len(list) > 300 {
		list = list[:300]
	}
	c.procs.Store(procSnapshot{Items: list, Ts: now.Unix()})
	notifyEvent(&c.procEvents)
}

// Procs 返回排序后的进程副本，sortBy 支持 cpu/mem/pid/name。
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
