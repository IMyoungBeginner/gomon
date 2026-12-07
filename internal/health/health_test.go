// 健康评分测试：覆盖未就绪、健康状态、CPU 分级阈值、磁盘与 inode、负载归一化、
// 网卡增量与虚拟网卡排除、服务失败、分数边界与等级映射。
package health

import (
	"testing"

	"gomon/internal/model"
)

func baseSnap() model.Snapshot {
	return model.Snapshot{
		Ts:   1700000000,
		Host: model.Host{Name: "test-1", OS: "Linux", Kernel: "6.8.0", Cores: 4},
		CPU:  model.CPU{Pct: 10, Cores: []float64{10, 10, 10, 10}},
		Mem:  model.Mem{Total: 16 << 30, Used: 4 << 30, Pct: 25},
		Disks: []model.Disk{
			{Mount: "/", Device: "/dev/sda1", Total: 100 << 30, Used: 40 << 30, Avail: 60 << 30, Pct: 40, InodePct: 10, Util: 5},
		},
		Net:    model.Net{Ifaces: map[string]model.NetIf{"eth0": {Name: "eth0", State: "up"}}},
		Load:   [3]float64{0.5, 0.4, 0.3},
		Uptime: 3600,
	}
}

func findCheck(rep model.HealthReport, id string) *model.HealthCheck {
	for i := range rep.Checks {
		if rep.Checks[i].ID == id {
			return &rep.Checks[i]
		}
	}
	return nil
}

func TestEvaluateNotReady(t *testing.T) {
	rep := Evaluate(model.Snapshot{}, nil, nil, model.Snapshot{})
	if rep.Ready {
		t.Fatal("空快照不应就绪")
	}
	if rep.Score != 0 || rep.Grade != "unknown" {
		t.Fatalf("未就绪评分 = %d/%s, want 0/unknown", rep.Score, rep.Grade)
	}
	if got := ExitCode(rep); got != 2 {
		t.Fatalf("未就绪退出码 = %d, want 2", got)
	}
}

func TestEvaluateHealthy(t *testing.T) {
	rep := Evaluate(baseSnap(), []model.Service{{Name: "nginx.service", Active: "active"}}, nil, model.Snapshot{})
	if !rep.Ready || rep.Score != 100 || rep.Grade != "healthy" || rep.Issues != 0 {
		t.Fatalf("健康机器 = ready:%v score:%d grade:%s issues:%d, want true/100/healthy/0", rep.Ready, rep.Score, rep.Grade, rep.Issues)
	}
	if got := ExitCode(rep); got != 0 {
		t.Fatalf("退出码 = %d, want 0", got)
	}
}

func TestEvaluateCPULevels(t *testing.T) {
	s := baseSnap()
	s.CPU.Pct = 90
	rep := Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 90 || rep.Grade != "healthy" || ExitCode(rep) != 1 {
		t.Fatalf("CPU 90%% = %d/%s/exit%d, want 90/healthy/1", rep.Score, rep.Grade, ExitCode(rep))
	}
	if c := findCheck(rep, "cpu"); c == nil || c.Level != LevelWarn {
		t.Fatalf("CPU 检查 = %+v, want warn", c)
	}

	s.CPU.Pct = 96
	rep = Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 80 || rep.Grade != "notice" || ExitCode(rep) != 2 {
		t.Fatalf("CPU 96%% = %d/%s/exit%d, want 80/notice/2", rep.Score, rep.Grade, ExitCode(rep))
	}
	if c := findCheck(rep, "cpu"); c == nil || c.Level != LevelCrit {
		t.Fatalf("CPU 检查 = %+v, want crit", c)
	}
}

func TestEvaluateDiskAndInode(t *testing.T) {
	s := baseSnap()
	s.Disks[0].Pct = 96
	rep := Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 70 || rep.Grade != "risk" {
		t.Fatalf("磁盘 96%% = %d/%s, want 70/risk", rep.Score, rep.Grade)
	}

	s = baseSnap()
	s.Disks[0].InodePct = 90
	rep = Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 95 || ExitCode(rep) != 1 {
		t.Fatalf("inode 90%% = %d/exit%d, want 95/1", rep.Score, ExitCode(rep))
	}
}

func TestEvaluateLoadNormalizedByCores(t *testing.T) {
	s := baseSnap()
	s.Load[0] = 6.1 // 4 核，负载比 1.525
	rep := Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 95 || ExitCode(rep) != 1 {
		t.Fatalf("负载 6.1/4 核 = %d/exit%d, want 95/1", rep.Score, ExitCode(rep))
	}
}

func TestEvaluateNetwork(t *testing.T) {
	// 网卡 down。
	s := baseSnap()
	s.Net.Ifaces["eth0"] = model.NetIf{Name: "eth0", State: "down"}
	rep := Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 95 {
		t.Fatalf("网卡 down 得分 = %d, want 95", rep.Score)
	}

	// 增量错误。
	prev := baseSnap()
	s = baseSnap()
	iface := s.Net.Ifaces["eth0"]
	iface.RxErr = 3
	s.Net.Ifaces["eth0"] = iface
	rep = Evaluate(s, nil, nil, prev)
	if rep.Score != 97 || findCheck(rep, "net_err").Level != LevelWarn {
		t.Fatalf("增量错误 = %d/%s, want 97/warn", rep.Score, findCheck(rep, "net_err").Level)
	}

	// 计数回退时只提示，不扣分。
	prev = baseSnap()
	iface = prev.Net.Ifaces["eth0"]
	iface.RxErr = 5
	prev.Net.Ifaces["eth0"] = iface
	s = baseSnap()
	rep = Evaluate(s, nil, nil, prev)
	if rep.Score != 100 || findCheck(rep, "net_err").Level != LevelInfo {
		t.Fatalf("计数回退 = %d/%s, want 100/info", rep.Score, findCheck(rep, "net_err").Level)
	}

	// 虚拟网桥默认 down 不应误报。
	s = baseSnap()
	s.Net.Ifaces["docker0"] = model.NetIf{Name: "docker0", State: "down"}
	rep = Evaluate(s, nil, nil, model.Snapshot{})
	if rep.Score != 100 || findCheck(rep, "net_down") != nil {
		t.Fatalf("虚拟网桥 down = %d/%v, want 100/无警告", rep.Score, findCheck(rep, "net_down"))
	}

	// 首次无基线。
	rep = Evaluate(baseSnap(), nil, nil, model.Snapshot{})
	if findCheck(rep, "net_err").Level != LevelInfo {
		t.Fatalf("首次采样网卡检查 = %s, want info", findCheck(rep, "net_err").Level)
	}
}

func TestEvaluateServiceFailed(t *testing.T) {
	rep := Evaluate(baseSnap(), []model.Service{
		{Name: "nginx.service", Active: "active"},
		{Name: "mysql.service", Active: "failed"},
	}, nil, model.Snapshot{})
	if rep.Score != 95 || ExitCode(rep) != 1 {
		t.Fatalf("服务失败 = %d/exit%d, want 95/1", rep.Score, ExitCode(rep))
	}
	c := findCheck(rep, "service")
	if c == nil || c.Level != LevelWarn {
		t.Fatalf("服务检查 = %+v, want warn", c)
	}
}

func TestEvaluateClampAndExit(t *testing.T) {
	s := baseSnap()
	s.CPU.Pct = 100
	s.Mem.Pct = 100
	s.Disks[0].Pct = 100
	s.Disks[0].InodePct = 100
	s.Disks[0].Util = 100
	s.Load[0] = 100
	s.Net.Ifaces["eth0"] = model.NetIf{Name: "eth0", State: "down"}
	rep := Evaluate(s, []model.Service{{Name: "x.service", Active: "failed"}}, nil, model.Snapshot{})
	if rep.Score != 0 || rep.Grade != "critical" || ExitCode(rep) != 2 {
		t.Fatalf("全满 = %d/%s/exit%d, want 0/critical/2", rep.Score, rep.Grade, ExitCode(rep))
	}
}

func TestGradeForScore(t *testing.T) {
	cases := []struct {
		score int
		grade string
	}{
		{100, "healthy"}, {90, "healthy"}, {89, "notice"}, {75, "notice"},
		{74, "risk"}, {60, "risk"}, {59, "critical"}, {0, "critical"},
	}
	for _, c := range cases {
		if got, _ := gradeForScore(c.score); got != c.grade {
			t.Fatalf("score %d = %s, want %s", c.score, got, c.grade)
		}
	}
}
