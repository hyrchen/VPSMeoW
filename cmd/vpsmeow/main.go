// VPSMeoW：VPS 补货、商家公告与博主文章的个人监控看板。
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/store"
	"github.com/hyrchen/VPSMeoW/internal/web"
)

func main() {
	// 默认值即容器内的约定路径，正常部署无需任何参数或环境变量。
	addr := flag.String("addr", ":8080", "监听地址")
	dataDir := flag.String("data", "/data", "数据目录")
	resetAuth := flag.Bool("reset-auth", false, "清除管理员账号与会话后退出，下次访问重新初始化")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if *resetAuth {
		if err := resetAccount(*dataDir); err != nil {
			slog.Error("重置账号失败", "err", err)
			os.Exit(1)
		}
		slog.Info("账号已重置，重新访问页面即可创建新账号")
		return
	}
	if err := run(*addr, *dataDir); err != nil {
		slog.Error("启动或运行失败", "err", err)
		os.Exit(1)
	}
}

func resetAccount(dataDir string) error {
	st, err := store.Open(filepath.Join(dataDir, "vpsmeow.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Delete(context.Background(), "auth"); err != nil {
		return err
	}
	return st.DeleteAllSessions(context.Background())
}

func run(addr, dataDir string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(filepath.Join(dataDir, "vpsmeow.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	a, err := app.New(ctx, st)
	if err != nil {
		return err
	}
	srv, err := web.New(a)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// SSE 连接不会自行结束，超时后强制关闭。
		if err := httpSrv.Shutdown(shutdown); err != nil {
			httpSrv.Close()
		}
	}()

	slog.Info("VPSMeoW 已启动", "version", app.Version, "addr", addr, "data", dataDir)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		stop()
		<-done
		return err
	}
	<-done
	slog.Info("已退出")
	return nil
}
