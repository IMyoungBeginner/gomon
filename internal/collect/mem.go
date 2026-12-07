// 内存采集：解析 /proc/meminfo 的 MemTotal / MemAvailable / SwapTotal / SwapFree 等行。
//
// 同时返回 MemTotal，供进程 RSS 占比计算复用，避免重复读文件。
package collect

import (
	"strings"

	"gomon/internal/model"
)

// sampleMem 解析 /proc/meminfo，返回内存指标与 MemTotal（供进程占比计算）。
func (c *Collector) sampleMem() (model.Mem, uint64) {
	var m model.Mem
	lines, err := readLines("/proc/meminfo")
	if err != nil {
		return m, 0
	}
	kv := make(map[string]uint64, 24)
	for _, line := range lines {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		f := strings.Fields(parts[1])
		if len(f) == 0 {
			continue
		}
		kv[parts[0]] = parseUint(f[0]) * 1024
	}

	m.Total = kv["MemTotal"]
	if m.Total == 0 {
		return m, 0
	}
	m.Available = kv["MemAvailable"]
	if m.Available == 0 {
		// 旧内核无 MemAvailable，退化为 Free+Buffers+Cached。
		m.Available = kv["MemFree"] + kv["Buffers"] + kv["Cached"]
	}
	m.Used = sub(m.Total, m.Available)
	m.Buffers = kv["Buffers"]
	m.Cached = sub(kv["Cached"]+kv["SReclaimable"], kv["Shmem"])
	m.Pct = round1(float64(m.Used) / float64(m.Total) * 100)

	m.SwapTotal = kv["SwapTotal"]
	m.SwapUsed = sub(m.SwapTotal, kv["SwapFree"])
	if m.SwapTotal > 0 {
		m.SwapPct = round1(float64(m.SwapUsed) / float64(m.SwapTotal) * 100)
	}
	return m, m.Total
}
