# AGENTS.md

本文件为在此仓库工作的编码助手提供项目约定。gomon 是一个面向个人 Linux 服务器的单机监控面板：
Go 单二进制 + 内嵌前端，无数据库、无第三方依赖、无外部请求。

## 构建与验证

```bash
make build     # 编译 ./gomon（CGO_ENABLED=0，静态链接）
make test      # go test ./...
make vet       # go vet ./...
make run       # 编译后执行 --once，打印一份采样 JSON
make build-all # 交叉编译 amd64 / arm64 / armv7
./gomon --once # 手动输出一次采集结果，便于核对
```

提交前必须全部通过：`gofmt -l cmd internal web`（应无输出）、`make build`、`make vet`、`make test`。
Go 版本为 1.21，`go.mod` 不应出现 `require` 依赖。

## 目录与职责

```
cmd/gomon/main.go        装配与启动（配置 -> 采集 -> 拨测 -> HTTP）
internal/config/         命令行 / 环境变量 / JSON 配置文件合并、校验、密码哈希
internal/model/          JSON 契约（前后端共享的数据结构）
internal/collect/        采集器：cpu / mem / disk / net / proc / services / stun
internal/alert/          告警规则评估与 webhook 通知
internal/probe/          HTTP / TCP 拨测
internal/docker/         Docker Engine API 客户端（直连 unix socket，无 SDK）
internal/apps/           内置应用商店目录（镜像、端口、环境变量、数据卷）
internal/server/         路由、中间件、认证、限流、Docker / 应用 / 文件 / 日志 / 导出
web/                     go:embed 内嵌前端（embed.go + 页面 / 脚本 / 样式）
install.sh               交互式安装 / 卸载脚本
```

## 架构约束

- **零第三方依赖**：只用标准库。不要新增 `go.sum` 或外部模块；Docker 通过 unix socket 手写 HTTP 协议。
- **单写多读**：采集在独立 goroutine 完成，结果整体写入 `atomic.Value`；HTTP 与 WebSocket 只做无锁读取。
- **分层单向依赖**：`server` 只依赖 `Source` / `DockerSource` 接口，`collect` 只依赖 `model`，便于用假数据测试。
- **前端完全内嵌**：所有页面、脚本、样式必须加入 [web/embed.go](web/embed.go) 的 `go:embed` 列表；新页面还需在
  [server.go](internal/server/server.go) 的 `pageSpecs` 注册并添加路由。禁止引用任何外部 CDN 或第三方资源。
- **采样降频**：基础指标 5s、进程 10s、磁盘 15s；新增重采集项应使用独立且更长的间隔。

## 安全不变量（不得破坏）

- 默认仅监听 `127.0.0.1`；监听非回环地址且未设置密码时必须拒绝启动，除非显式 `--insecure`。
- `/healthz` 免鉴权探活，且不泄露敏感信息。
- 所有写操作（Docker 启停、应用安装/卸载、文件上传/删除等）必须调用 `csrfOK`：校验
  `X-Requested-With: gomon` 与同源 `Origin` / `Referer`；无自定义头的表单提交用 `sameOrigin`。
- 破坏性操作受 `allow_destructive` 总开关约束，关闭时返回 403。
- 文件管理路径必须经过 `Clean`、`Rel`、`EvalSymlinks` 三重校验，拒绝 `..`、绝对路径与指向根目录外的软链；
  上传先写临时文件再原子落盘。
- 认证失败按 IP 限流（1 分钟 10 次）；认证采用会话 Cookie + Basic Auth 双模式，会话重启失效。
- 静态资源设置 `Cache-Control: no-cache`，避免升级后浏览器使用旧缓存。

## 编码约定

- 注释使用中文；导出的类型、函数、字段需有说明性注释。
- HTTP 处理统一使用 `writeJSON` 输出，错误信息不要回显内部路径或敏感内容。
- 新增配置项时必须同步：`config.Config` 字段、默认值、命令行 flag、校验逻辑、`README.md` 配置表；
  若安装脚本可配置，还需同步 `install.sh` 与对应 `GOMON_*` 环境变量。优先级：命令行 > 环境变量 > 配置文件 > 默认值。
- Docker 请求首次通过 `/version` 协商 API 版本，失败回退无版本路径；日志使用 8 字节多路复用帧解码，失败回退原始文本。
- 新增页面遵循现有模式：`web/<name>.html` + `<name>.js`，复用 `layout.html` 与 `style.css` 的暗色语义 token。
- 保持简洁，不做与任务无关的重构；不引入向后兼容的冗余代码。

## 测试

- 使用标准库 `testing`，优先表驱动；HTTP 相关用 `httptest`。
- 采集逻辑应拆出纯函数以便测试（参考 [collect/collect_test.go](internal/collect/collect_test.go)）。
- 新增功能或修复缺陷需补充对应测试，尤其是路径校验、CSRF、认证、配置解析等安全相关逻辑。

## 不要提交

构建产物 `gomon`、`dist/`、`bin/`，本地配置 `*.local.json`，日志与临时文件 `*.log`、`*.tmp`，以及编辑器目录
（见 `.gitignore`）。
