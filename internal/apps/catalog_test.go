package apps

import "testing"

func TestCatalogValid(t *testing.T) {
	if err := validate(catalog); err != nil {
		t.Fatalf("内置目录校验失败: %v", err)
	}
	if len(catalog) == 0 {
		t.Fatal("内置目录为空")
	}
}

func TestFind(t *testing.T) {
	a, ok := Find("redis")
	if !ok {
		t.Fatal("未找到内置应用 redis")
	}
	if a.Ref() != "redis:7.4-alpine" {
		t.Fatalf("镜像引用错误: %s", a.Ref())
	}
	if a.ContainerName() != "gomon-redis" {
		t.Fatalf("容器名错误: %s", a.ContainerName())
	}
	if got := a.Binds(); len(got) != 1 || got[0] != "gomon-redis-data:/data" {
		t.Fatalf("数据卷绑定错误: %v", got)
	}
	if _, ok := Find("../../etc"); ok {
		t.Fatal("非法 ID 不应命中")
	}
}

func TestValidateRejectsBadEntries(t *testing.T) {
	base := App{ID: "demo", Name: "Demo", Category: "测试", Description: "x", Image: "demo", Tag: "1"}
	cases := map[string]func(*App){
		"重复 ID":         func(a *App) {},
		"非法 ID":         func(a *App) { a.ID = "Demo!" },
		"缺少标签":          func(a *App) { a.Tag = "" },
		"端口越界":          func(a *App) { a.Ports = []Port{{Host: 0, Container: 80}} },
		"端口协议非法":        func(a *App) { a.Ports = []Port{{Host: 80, Container: 80, Proto: "sctp"}} },
		"环境变量无等号":       func(a *App) { a.Env = []string{"FOO"} },
		"数据卷非绝对路径":      func(a *App) { a.Volumes = []Volume{{Name: "data", Path: "data"}} },
		"capability 非法": func(a *App) { a.CapAdd = []string{"net-admin"} },
		"设备路径非 /dev":    func(a *App) { a.Devices = []string{"/etc/passwd"} },
	}
	for name, mutate := range cases {
		items := []App{base, base}
		if name != "重复 ID" {
			items = []App{base}
		}
		mutate(&items[0])
		if err := validate(items); err == nil {
			t.Errorf("%s: 期望校验失败", name)
		}
	}
}
