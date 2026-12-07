// gomon 程序的入口：负责装配配置、采集器、拨测器、告警引擎与 HTTP 服务。
//
// 启动后有三种运行形态：
//   - 默认：以守护服务方式运行，采集 + 拨测 + HTTP 面板常驻，直到收到 SIGINT/SIGTERM；
//   - --once：离线采两轮并打印一份 JSON 快照，便于人工核对指标；
//   - --diagnose：离线体检，不监听端口、不做外部探测，输出健康报告后按严重级别退出。
//
// 本文件只做装配与进程生命周期管理，不含任何采集、评分或业务判定逻辑。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gomon/internal/collect"
	"gomon/internal/config"
	"gomon/internal/docker"
	"gomon/internal/easytier"
	"gomon/internal/health"
	"gomon/internal/model"
	"gomon/internal/probe"
	"gomon/internal/server"
)

var version = "dev"

func main() {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "gomon:", err)
		os.Exit(2)
	}

	if cfg.ShowVer {
		fmt.Println("gomon", version)
		return
	}
	cfg.Version = version

	if cfg.Diagnose {
		col := collect.New(cfg)
		col.SampleOnce()
		prev := col.Snapshot()
		// 再隔 1 秒采一轮，让 CPU/网络速率与错误计数具备有效基线。
		time.Sleep(time.Second)
		col.SampleOnce()
		cur := col.Snapshot()
		rep := health.Evaluate(cur, col.Services().Items, col.Procs("", 0), prev)
		topCPU := col.Procs("cpu", 5)
		topMem := col.Procs("mem", 5)
		if cfg.JSON {
			out := struct {
				Report model.HealthReport `json:"report"`
				TopCPU []model.Proc       `json:"top_cpu"`
				TopMem []model.Proc       `json:"top_mem"`
			}{rep, topCPU, topMem}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(out); err != nil {
				fmt.Fprintln(os.Stderr, "gomon:", err)
				os.Exit(2)
			}
		} else {
			health.WriteText(os.Stdout, rep, cur, topCPU, topMem)
		}
		os.Exit(health.ExitCode(rep))
	}

	if cfg.Once {
		col := collect.New(cfg)
		col.SampleOnce()
		// 再隔 1 秒采一轮，让 CPU/网络速率具备有效基线。
		time.Sleep(time.Second)
		col.SampleOnce()
		out := struct {
			Snapshot model.Snapshot `json:"snapshot"`
			Procs    []model.Proc   `json:"procs"`
		}{col.Snapshot(), col.Procs("cpu", cfg.ProcLimit)}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			log.Fatalf("输出失败: %v", err)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	prober := probe.New(cfg.Probes)
	col := collect.New(cfg)
	col.AttachProber(prober)
	col.Start(ctx)
	prober.Start(ctx)

	et := easytier.New(cfg.EasyTier.CLI, cfg.EasyTier.RPCPortal)

	// 组网暴露模式：把监听地址切到 EasyTier 虚拟 IP，面板只经组网可达，不直接暴露在公网。
	if cfg.EasyTier.Expose {
		ip, err := et.VirtualIP(ctx)
		if err != nil {
			log.Fatalf("无法获取 EasyTier 虚拟 IP，未按 --easytier-expose 启动: %v", err)
		}
		if err := cfg.ApplyEasyTierHost(ip); err != nil {
			log.Fatalf("应用 EasyTier 虚拟 IP 失败: %v", err)
		}
		log.Printf("组网暴露模式：面板仅监听虚拟 IP %s，公网无法直接访问", ip)
	}

	// 组网状态由后台协程周期采集后写入快照，HTTP 层只读快照。
	// 避免每个接口都现场 fork 一个 easytier-cli 进程：并发 fork 会让
	// 写时复制内存翻倍，在 cgroup 内存上限下子进程会被内核杀掉；
	// 而在 CPU 配额受限时单次调用可能耗时一两秒，容易撞上接口超时。
	etCol := easytier.NewCollector(et, time.Duration(cfg.EasyTierCollectInterval)*time.Second, easytier.NewInstaller(cfg.EasyTier.GHProxy))
	etCol.Start(ctx)
	etSrc := easytier.NewSource(etCol, et)

	srv, err := server.New(cfg, col, docker.NewManager(cfg.DockerSocket), etSrc)
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}

	// 先绑定端口再启动，端口冲突时会自动改用空闲端口，这里打印实际地址。
	ln, addr, err := srv.Listen()
	if err != nil {
		log.Fatalf("启动失败: %v", err)
	}

	auth := "关闭"
	if cfg.AuthEnabled() {
		auth = "开启（用户 " + cfg.User + "）"
	}
	log.Printf("gomon %s | 监听 %s | 认证 %s | 采样 %ds/进程 %ds", version, addr, auth, cfg.Interval, cfg.ProcInterval)

	// 面板仍监听所有网卡时提示公网暴露风险，并给出改用组网的命令。
	if host, _, splitErr := net.SplitHostPort(addr); splitErr == nil && isWildcard(host) {
		if ip, ipErr := et.VirtualIP(ctx); ipErr == nil {
			log.Printf("警告：面板监听 %s 仍可被公网直接访问；如只需组网访问，请加 --easytier-expose "+
				"（将只监听 %s）或改用 --host 127.0.0.1", addr, ip)
		} else {
			log.Printf("警告：面板监听 %s 仍可被公网直接访问；如需隐藏可加 --host 127.0.0.1", addr)
		}
	}

	if err := srv.Serve(ctx, ln); err != nil {
		log.Fatalf("服务异常退出: %v", err)
	}
	log.Println("已退出")
}

// isWildcard 判断监听地址是否绑定所有网卡（公网可直接访问）。
func isWildcard(host string) bool {
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		return true
	}
	return false
}
