// systemd 服务状态采集：调用 systemctl show 读取配置中指定的单元，
// 得到 ActiveState / SubState / 内存占用 / 重启次数等信息。
//
// 仅在 config 中配置了服务列表时才执行，采样间隔 15 秒；未配置时不产生任何子进程。
package collect

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"gomon/internal/model"
)

// sampleServices 调用 systemctl show 读取配置中的单元状态，15 秒一次。
// 未配置服务时直接返回，不产生子进程。
func (c *Collector) sampleServices() {
	units := c.cfg.Services
	if len(units) == 0 {
		return
	}
	list := queryServices(units)
	c.services.Store(model.ServiceList{Ts: time.Now().Unix(), Items: list})
	notifyEvent(&c.serviceEvents)
}

func queryServices(units []string) []model.Service {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	props := "Id,Description,LoadState,ActiveState,SubState,UnitFileState,ActiveEnterTimestamp,MainPID,MemoryCurrent,NRestarts"
	args := append([]string{"show", "--no-pager", "-p", props}, units...)
	out, err := exec.CommandContext(ctx, "systemctl", args...).Output()
	if err != nil && len(out) == 0 {
		items := make([]model.Service, 0, len(units))
		for _, u := range units {
			items = append(items, model.Service{Name: u, Load: "not-found", Active: "unknown"})
		}
		return items
	}
	return parseServiceShow(string(out), units)
}

// parseServiceShow 解析 systemctl show 的 Key=Value 块输出，按配置顺序返回。
func parseServiceShow(out string, units []string) []model.Service {
	found := map[string]model.Service{}
	var cur model.Service
	flush := func() {
		if cur.Name != "" {
			found[cur.Name] = cur
		}
		cur = model.Service{}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "Id":
			cur.Name = v
		case "Description":
			cur.Description = v
		case "LoadState":
			cur.Load = v
		case "ActiveState":
			cur.Active = v
		case "SubState":
			cur.Sub = v
		case "UnitFileState":
			cur.UnitFile = v
		case "ActiveEnterTimestamp":
			if v != "" && v != "n/a" {
				if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", v); err == nil {
					cur.Since = t.Unix()
				}
			}
		case "MainPID":
			cur.MainPID, _ = strconv.Atoi(v)
		case "MemoryCurrent":
			if v != "" && v != "[not set]" {
				cur.Memory, _ = strconv.ParseUint(v, 10, 64)
			}
		case "NRestarts":
			cur.Restarts, _ = strconv.Atoi(v)
		}
	}
	flush()

	items := make([]model.Service, 0, len(units))
	for _, u := range units {
		if s, ok := found[u]; ok {
			items = append(items, s)
			continue
		}
		items = append(items, model.Service{Name: u, Load: "not-found", Active: "unknown"})
	}
	return items
}

// Services 返回最近一次采集的服务状态副本。
func (c *Collector) Services() model.ServiceList {
	v, _ := c.services.Load().(model.ServiceList)
	if v.Items == nil {
		v.Items = []model.Service{}
	}
	return v
}

// ServiceUpdates 返回服务状态更新通道；每次采样后旧通道关闭并替换。
func (c *Collector) ServiceUpdates() <-chan struct{} {
	return c.serviceEvents.Load().(chan struct{})
}
