package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gomon/internal/collect"
	"gomon/internal/config"
	"gomon/internal/docker"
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

	srv, err := server.New(cfg, col, docker.NewManager(cfg.DockerSocket))
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}

	auth := "关闭"
	if cfg.AuthEnabled() {
		auth = "开启（用户 " + cfg.User + "）"
	}
	log.Printf("gomon %s | 监听 %s | 认证 %s | 采样 %ds/进程 %ds", version, cfg.ListenAddr(), auth, cfg.Interval, cfg.ProcInterval)

	if err := srv.Run(ctx); err != nil {
		log.Fatalf("服务异常退出: %v", err)
	}
	log.Println("已退出")
}
