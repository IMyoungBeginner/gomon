// 卡死判定与进程终止测试：覆盖非 D 状态不判卡死、临界时长（5 / 60 秒）、
// /proc/locks 解析，以及受保护 PID 与非法终止动作的拒绝。
package collect

import "testing"

func TestJudgeStuck(t *testing.T) {
	cases := []struct {
		name      string
		state     string
		stateSec  int64
		waitChan  string
		wantStuck bool
	}{
		{"运行中不判卡死", "R", 600, "futex_wait", false},
		{"正常睡眠不判卡死", "S", 600, "wait_woken", false},
		{"短暂 D 状态不判卡死", "D", 10, "blkdev", false},
		{"长期 D 状态判卡死", "D", 120, "blkdev", true},
		{"D 状态等锁快速判卡死", "D", 10, "futex_wait", true},
		{"D 状态等互斥锁", "D", 30, "mutex_lock", true},
		{"D 状态等信号量", "D", 30, "down_write", true},
		{"临界点刚好达到阈值", "D", 60, "", true},
		{"D 状态未达阈值", "D", 59, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := judgeStuck(tc.state, tc.stateSec, tc.waitChan)
			if got.Stuck != tc.wantStuck {
				t.Fatalf("judgeStuck(%q, %d, %q).Stuck = %v, 期望 %v (reason=%q)",
					tc.state, tc.stateSec, tc.waitChan, got.Stuck, tc.wantStuck, got.Reason)
			}
			if got.Stuck && got.Reason == "" {
				t.Fatal("判定卡死时必须给出原因")
			}
		})
	}
}

func TestWaitHint(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"futex_wait", "futex_wait"},
		{"futex_wait_queue_me", "futex_wait_queue_me"},
		{"mutex_lock_nested", "mutex_lock_nested"},
		{"", ""},
		{"0", ""},
		{"schedule", ""},
	}
	for _, tc := range cases {
		if got := waitHint(tc.in); got != tc.want {
			t.Fatalf("waitHint(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestParseLocks(t *testing.T) {
	raw := "1: POSIX  ADVISORY  WRITE 1234 08:01:12345 0 EOF\n" +
		"1: -> POSIX  ADVISORY  WRITE 5678 08:01:12345 0 EOF\n" +
		"2: FLOCK  ADVISORY  WRITE 91011 08:02:222 0 EOF\n"

	entries := parseLocks(raw)
	if len(entries) != 3 {
		t.Fatalf("parseLocks 得到 %d 条, 期望 3 条: %+v", len(entries), entries)
	}
	if entries[0].pid != 1234 || entries[0].waiting {
		t.Fatalf("第一条应为持锁记录 pid=1234: %+v", entries[0])
	}
	if entries[1].pid != 5678 || !entries[1].waiting {
		t.Fatalf("第二条应为等待记录 pid=5678: %+v", entries[1])
	}
	if entries[1].id != entries[0].id {
		t.Fatalf("等待记录与持锁记录应共享锁标识: %q vs %q", entries[1].id, entries[0].id)
	}
	if entries[2].pid != 91011 {
		t.Fatalf("第三条 pid 解析错误: %+v", entries[2])
	}
}

func TestParseLocksIgnoresInvalid(t *testing.T) {
	entries := parseLocks("garbage\n\n1: POSIX ADVISORY WRITE notanum 08:01:1 0 EOF\n")
	if len(entries) != 0 {
		t.Fatalf("非法输入应被忽略, 实际得到 %+v", entries)
	}
}

func TestParseKillAction(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"term", "term", false},
		{"TERM", "term", false},
		{"sigterm", "term", false},
		{"kill", "kill", false},
		{"SIGKILL", "kill", false},
		{"", "", true},
		{"restart", "", true},
	}
	for _, tc := range cases {
		got, err := ParseKillAction(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ParseKillAction(%q) 应当报错", tc.in)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ParseKillAction(%q) 报错: %v", tc.in, err)
		}
		if string(got) != tc.want {
			t.Fatalf("ParseKillAction(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestKillProcessRejectsInvalidAndProtected(t *testing.T) {
	if err := killProcess(0, "term"); err == nil {
		t.Fatal("PID 0 应被拒绝")
	}
	if err := killProcess(-1, "term"); err == nil {
		t.Fatal("负数 PID 应被拒绝")
	}
	if err := killProcess(1, "kill"); err == nil {
		t.Fatal("PID 1 受保护，应被拒绝")
	}
	if err := killProcess(99999999, "term"); err == nil {
		t.Fatal("不存在的进程应被拒绝")
	}
}
