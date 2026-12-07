// /proc 读取的基础工具函数：读文件、解析无符号整数、四舍五入、宿主信息、
// 负载、运行时长、挂载点转义与用户名解析等。
//
// 这些是采集层共用的低层辅助，不含业务判定，被本包其他文件广泛复用。
package collect

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"gomon/internal/model"
)

// clockTicks 是 /proc 中 jiffies 的频率，Linux 上 USER_HZ 恒为 100。
const clockTicks = 100

var pageSize = uint64(os.Getpagesize())

func readLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.TrimRight(string(b), "\n")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}

func parseUint(s string) uint64 {
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func sub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func readHost() model.Host {
	h := model.Host{Cores: runtime.NumCPU()}
	if name, err := os.Hostname(); err == nil {
		h.Name = name
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		h.Kernel = strings.TrimSpace(string(b))
	}
	h.OS = readOSName()
	return h
}

func readOSName() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "Linux"
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}
	return "Linux"
}

func readLoad() ([3]float64, model.Tasks) {
	var load [3]float64
	var tasks model.Tasks
	lines, err := readLines("/proc/loadavg")
	if err != nil || len(lines) == 0 {
		return load, tasks
	}
	f := strings.Fields(lines[0])
	if len(f) >= 3 {
		load[0], _ = strconv.ParseFloat(f[0], 64)
		load[1], _ = strconv.ParseFloat(f[1], 64)
		load[2], _ = strconv.ParseFloat(f[2], 64)
	}
	if len(f) >= 4 {
		if p := strings.SplitN(f[3], "/", 2); len(p) == 2 {
			tasks.Running, _ = strconv.Atoi(p[0])
			tasks.Total, _ = strconv.Atoi(p[1])
		}
	}
	return load, tasks
}

func readUptime() float64 {
	lines, err := readLines("/proc/uptime")
	if err != nil || len(lines) == 0 {
		return 0
	}
	f := strings.Fields(lines[0])
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// unescapeMount 还原 /proc/mounts 中 \040 形式的八进制转义。
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')*64 + (s[i+2]-'0')*8 + (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

var (
	userOnce sync.Once
	userMap  = map[uint32]string{}
)

func userName(uid uint32) string {
	userOnce.Do(func() {
		b, err := os.ReadFile("/etc/passwd")
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Split(line, ":")
			if len(f) < 3 {
				continue
			}
			u, err := strconv.ParseUint(f[2], 10, 32)
			if err != nil {
				continue
			}
			userMap[uint32(u)] = f[0]
		}
	})
	if name, ok := userMap[uid]; ok {
		return name
	}
	return strconv.FormatUint(uint64(uid), 10)
}

func fileUID(path string) uint32 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return sys.Uid
	}
	return 0
}
