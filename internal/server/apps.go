package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"gomon/internal/apps"
	"gomon/internal/docker"
)

// appLabel 标记由应用商店创建的容器，卸载时据此识别。
const appLabel = "gomon.app"

// appInstallTimeout 覆盖拉取镜像、创建与启动容器，避免任务永久挂起。
const appInstallTimeout = 15 * time.Minute

// appJob 记录一次安装任务的状态，供前端轮询展示。
type appJob struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Updated int64  `json:"updated"`
}

// appJobs 保存每个应用的安装任务；同一应用同一时间只允许一个任务。
type appJobs struct {
	mu   sync.Mutex
	jobs map[string]*appJob
}

func newAppJobs() *appJobs { return &appJobs{jobs: map[string]*appJob{}} }

func (a *appJobs) get(id string) (appJob, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j, ok := a.jobs[id]
	if !ok {
		return appJob{}, false
	}
	return *j, true
}

// running 判断该应用是否有进行中的安装任务。
func (a *appJobs) running(id string) bool {
	j, ok := a.get(id)
	if !ok {
		return false
	}
	switch j.Status {
	case "pulling", "creating", "starting":
		return true
	}
	return false
}

func (a *appJobs) set(id, status, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.jobs[id] = &appJob{Status: status, Message: msg, Updated: time.Now().Unix()}
}

func (a *appJobs) drop(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.jobs, id)
}

// appView 是返回给前端的应用条目：目录信息 + 本机安装状态 + 安装进度。
// Ports 是目录声明的端口提示，Published 是容器实际发布的端口。
type appView struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Category    string        `json:"category"`
	Description string        `json:"description"`
	Image       string        `json:"image"`
	Tag         string        `json:"tag"`
	Website     string        `json:"website,omitempty"`
	Ports       []apps.Port   `json:"ports"`
	Installed   bool          `json:"installed"`
	State       string        `json:"state"`
	Container   string        `json:"container"`
	Published   []docker.Port `json:"published"`
	Job         *appJob       `json:"job,omitempty"`
}

// handleAppsAPI 处理 /api/apps/ 下的应用列表与安装、启停、卸载。
func (s *Server) handleAppsAPI(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Docker 功能未启用"})
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/apps/"), "/")
	if rest == "" {
		if !allowRead(w, r) {
			return
		}
		s.writeApps(w, r)
		return
	}

	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	app, ok := apps.Find(parts[0])
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "未知应用"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站请求"})
		return
	}

	switch parts[1] {
	case "install":
		s.handleAppInstall(w, r, app)
	case "start", "stop":
		s.handleAppAction(w, r, app, parts[1])
	case "uninstall":
		s.handleAppUninstall(w, r, app)
	default:
		http.NotFound(w, r)
	}
}

// writeApps 返回目录与每项的本机状态；容器列表与任务状态来自同一时刻。
func (s *Server) writeApps(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	found, err := s.docker.List(ctx)
	if err != nil {
		s.writeDockerError(w, err)
		return
	}
	byApp, byName := indexAppContainers(found)

	items := make([]appView, 0, len(apps.All()))
	for _, a := range apps.All() {
		v := appView{
			ID:          a.ID,
			Name:        a.Name,
			Category:    a.Category,
			Description: a.Description,
			Image:       a.Image,
			Tag:         a.Tag,
			Website:     a.Website,
			Ports:       a.Ports,
			Container:   a.ContainerName(),
		}
		c, ok := byApp[a.ID]
		if !ok {
			c, ok = byName[a.ContainerName()]
		}
		if ok {
			v.Installed = true
			v.State = c.State
			v.Container = c.Name
			v.Published = c.Ports
		}
		if job, ok := s.apps.get(a.ID); ok {
			v.Job = &job
		}
		items = append(items, v)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"docker":      true,
		"destructive": s.cfg.AllowDestructive,
		"count":       len(items),
		"items":       items,
	})
}

// indexAppContainers 按标签与容器名建立索引，兼容标签缺失的旧容器。
func indexAppContainers(items []docker.Container) (map[string]docker.Container, map[string]docker.Container) {
	byApp := make(map[string]docker.Container, len(items))
	byName := make(map[string]docker.Container, len(items))
	for _, c := range items {
		byName[c.Name] = c
		if id := c.Labels[appLabel]; id != "" {
			byApp[id] = c
		}
	}
	return byApp, byName
}

func findAppContainer(items []docker.Container, app apps.App) (docker.Container, bool) {
	byApp, byName := indexAppContainers(items)
	if c, ok := byApp[app.ID]; ok {
		return c, true
	}
	c, ok := byName[app.ContainerName()]
	return c, ok
}

// handleAppInstall 校验危险开关与安装状态后，异步执行安装。
func (s *Server) handleAppInstall(w http.ResponseWriter, r *http.Request, app apps.App) {
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "安装应用需要以 --allow-destructive 启动 gomon"})
		return
	}
	if s.apps.running(app.ID) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "该应用正在安装中"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	items, err := s.docker.List(ctx)
	if err != nil {
		s.writeDockerError(w, err)
		return
	}
	if c, ok := findAppContainer(items, app); ok {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "应用已安装（容器 " + c.Name + "），请先启动或卸载",
		})
		return
	}

	s.apps.set(app.ID, "pulling", "准备拉取镜像 "+app.Ref())
	go s.runInstall(app)
	writeJSON(w, http.StatusAccepted, map[string]string{"result": "started", "id": app.ID})
}

// runInstall 后台完成拉取镜像、创建容器与启动，全过程进度写入任务表。
func (s *Server) runInstall(app apps.App) {
	ctx, cancel := context.WithTimeout(context.Background(), appInstallTimeout)
	defer cancel()

	s.apps.set(app.ID, "pulling", "拉取镜像 "+app.Ref())
	last := time.Time{}
	err := s.docker.PullImage(ctx, app.Ref(), func(msg string) {
		// 拉取进度行很密集，限制上报频率，避免无谓的锁竞争。
		if time.Since(last) < 500*time.Millisecond {
			return
		}
		last = time.Now()
		s.apps.set(app.ID, "pulling", msg)
	})
	if err != nil {
		s.apps.set(app.ID, "error", "拉取镜像失败: "+err.Error())
		return
	}

	ports := make([]docker.PortBinding, 0, len(app.Ports))
	for _, p := range app.Ports {
		ports = append(ports, docker.PortBinding{HostPort: p.Host, ContainerPort: p.Container, Proto: p.Proto})
	}
	spec := docker.CreateSpec{
		Name:    app.ContainerName(),
		Image:   app.Ref(),
		Env:     app.Env,
		Labels:  map[string]string{appLabel: app.ID},
		Binds:   app.Binds(),
		Ports:   ports,
		Restart: "unless-stopped",
		CapAdd:  app.CapAdd,
		Devices: app.Devices,
	}

	s.apps.set(app.ID, "creating", "创建容器 "+spec.Name)
	if _, err := s.docker.CreateContainer(ctx, spec); err != nil {
		s.apps.set(app.ID, "error", "创建容器失败: "+err.Error())
		return
	}

	s.apps.set(app.ID, "starting", "启动容器 "+spec.Name)
	if err := s.docker.Action(ctx, spec.Name, "start"); err != nil {
		s.apps.set(app.ID, "error", "启动容器失败: "+err.Error())
		return
	}
	s.apps.set(app.ID, "done", "安装完成，容器 "+spec.Name+" 已启动")
}

func (s *Server) handleAppAction(w http.ResponseWriter, r *http.Request, app apps.App, action string) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	items, err := s.docker.List(ctx)
	if err != nil {
		s.writeDockerError(w, err)
		return
	}
	c, ok := findAppContainer(items, app)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "应用未安装"})
		return
	}
	if err := s.docker.Action(ctx, c.ID, action); err != nil {
		s.writeDockerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok", "action": action, "id": app.ID})
}

// handleAppUninstall 删除容器并保留数据卷，便于重新安装后恢复数据。
func (s *Server) handleAppUninstall(w http.ResponseWriter, r *http.Request, app apps.App) {
	if !s.cfg.AllowDestructive {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "卸载应用需要以 --allow-destructive 启动 gomon"})
		return
	}
	if s.apps.running(app.ID) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "安装进行中，无法卸载"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	items, err := s.docker.List(ctx)
	if err != nil {
		s.writeDockerError(w, err)
		return
	}
	c, ok := findAppContainer(items, app)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "应用未安装"})
		return
	}
	if err := s.docker.RemoveContainer(ctx, c.Name); err != nil {
		s.writeDockerError(w, err)
		return
	}
	s.apps.drop(app.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"result": "ok", "id": app.ID, "volumes_kept": true,
	})
}
