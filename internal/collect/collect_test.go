// 采集层纯函数测试：覆盖 /proc/stat 与 /proc/<pid>/stat 的解析，
// 以及挂载点八进制转义的处理。
package collect

import "testing"

func TestParseCPUTimes(t *testing.T) {
	// user nice system idle iowait irq softirq steal
	got := parseCPUTimes([]string{"100", "0", "50", "800", "50", "0", "0", "0"})
	if got.total != 1000 || got.idle != 850 {
		t.Fatalf("parseCPUTimes = %+v, want total=1000 idle=850", got)
	}
	prev := cpuTimes{total: 1000, idle: 850}
	cur := cpuTimes{total: 2000, idle: 1750}
	if p := cpuPct(prev, cur); p != 10 {
		t.Fatalf("cpuPct = %v, want 10", p)
	}
	if p := cpuPct(cpuTimes{}, cur); p != 0 {
		t.Fatalf("首轮无基线时 cpuPct = %v, want 0", p)
	}
}

func TestParseProcStat(t *testing.T) {
	raw := []byte("1234 (my proc) S 1 1234 1234 0 -1 4194560 100 0 0 0 10 20 0 0 20 0 3 0 5000 1000000 250 18446744073709551615\n")
	p, ok := parseProcStat(raw)
	if !ok {
		t.Fatal("parseProcStat 返回失败")
	}
	if p.Name != "my proc" {
		t.Fatalf("Name = %q, want \"my proc\"", p.Name)
	}
	if p.State != "S" {
		t.Fatalf("State = %q, want S", p.State)
	}
	if p.utime != 10 || p.stime != 20 {
		t.Fatalf("utime/stime = %d/%d, want 10/20", p.utime, p.stime)
	}
	if p.Threads != 3 {
		t.Fatalf("Threads = %d, want 3", p.Threads)
	}
	if p.RSS != 250*pageSize {
		t.Fatalf("RSS = %d, want %d", p.RSS, 250*pageSize)
	}
}

func TestParseProcStatWithParenthesis(t *testing.T) {
	raw := []byte("9 (a)b) R 1 9 9 0 -1 0 0 0 0 0 1 2 0 0 20 0 1 0 5000 1000 10 0\n")
	p, ok := parseProcStat(raw)
	if !ok {
		t.Fatal("parseProcStat 返回失败")
	}
	if p.Name != "a)b" {
		t.Fatalf("Name = %q, want \"a)b\"", p.Name)
	}
	if p.utime != 1 || p.stime != 2 {
		t.Fatalf("utime/stime = %d/%d, want 1/2", p.utime, p.stime)
	}
}

func TestUnescapeMount(t *testing.T) {
	cases := map[string]string{
		`/mnt/disk\040one`: `/mnt/disk one`,
		`/a\134b`:          `/a\b`,
		`/plain`:           `/plain`,
	}
	for in, want := range cases {
		if got := unescapeMount(in); got != want {
			t.Fatalf("unescapeMount(%q) = %q, want %q", in, got, want)
		}
	}
}
