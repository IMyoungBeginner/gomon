package collect

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gomon/internal/model"
)

// ProcDetail 汇总 /proc/<pid> 下的只读信息。权限不足的字段留空，不影响其余部分。
func (c *Collector) ProcDetail(pid int) (model.ProcDetail, error) {
	if pid <= 0 {
		return model.ProcDetail{}, fmt.Errorf("无效的 PID")
	}
	base := "/proc/" + strconv.Itoa(pid)
	status, err := os.ReadFile(base + "/status")
	if err != nil {
		return model.ProcDetail{}, fmt.Errorf("读取进程 %d 失败: %w", pid, err)
	}

	d := model.ProcDetail{PID: pid}
	var uid uint32
	for _, line := range strings.Split(string(status), "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch key {
		case "Name":
			d.Name = val
		case "State":
			d.State = val
		case "PPid":
			d.PPID, _ = strconv.Atoi(val)
		case "Threads":
			d.Threads, _ = strconv.Atoi(val)
		case "Uid":
			if f := strings.Fields(val); len(f) > 0 {
				uid = uint32(parseUint(f[0]))
			}
		case "VmRSS":
			d.RSS = parseKB(val)
		case "VmSize":
			d.VMSize = parseKB(val)
		case "VmSwap":
			d.Swap = parseKB(val)
		}
	}
	d.User = userName(uid)

	if raw, err := os.ReadFile(base + "/cmdline"); err == nil {
		d.Cmd = strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
	}
	if exe, err := os.Readlink(base + "/exe"); err == nil {
		d.Exe = exe
	}
	if cwd, err := os.Readlink(base + "/cwd"); err == nil {
		d.Cwd = cwd
	}
	if entries, err := os.ReadDir(base + "/fd"); err == nil {
		d.FDs = len(entries)
	}
	if raw, err := os.ReadFile(base + "/io"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(line, "read_bytes:"); ok {
				d.ReadBytes = parseUint(strings.TrimSpace(v))
			} else if v, ok := strings.CutPrefix(line, "write_bytes:"); ok {
				d.WriteBytes = parseUint(strings.TrimSpace(v))
			}
		}
	}
	if raw, err := os.ReadFile(base + "/cgroup"); err == nil {
		d.Cgroup = strings.TrimSpace(string(raw))
		if len(d.Cgroup) > 300 {
			d.Cgroup = d.Cgroup[:300] + "..."
		}
	}

	// starttime 为进程启动后经过的 jiffies，换算为绝对时间。
	if raw, err := os.ReadFile(base + "/stat"); err == nil {
		s := string(raw)
		if close := strings.LastIndexByte(s, ')'); close > 0 {
			f := strings.Fields(s[close+1:])
			if len(f) > 19 {
				boot := time.Now().Add(-time.Duration(readUptime() * float64(time.Second)))
				d.Started = boot.Unix() + int64(parseUint(f[19])/clockTicks)
			}
		}
	}
	if d.Started > 0 {
		d.UptimeSec = time.Now().Unix() - d.Started
	}

	// CPU/内存占用复用最近一次进程快照，保证与列表口径一致。
	if c.memTotal > 0 {
		d.MemPct = round1(float64(d.RSS) / float64(c.memTotal) * 100)
	}
	if v, ok := c.procs.Load().(procSnapshot); ok {
		for _, p := range v.Items {
			if p.PID == pid {
				d.CPU = p.CPU
				d.MemPct = p.Mem
				break
			}
		}
	}
	return d, nil
}

func parseKB(s string) uint64 {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0
	}
	return parseUint(f[0]) * 1024
}
