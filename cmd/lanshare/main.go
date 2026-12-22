//go:build windows

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"lanshare/internal/app"
	"lanshare/internal/config"
	"lanshare/internal/lifecycle"
	"lanshare/internal/tray"
	"lanshare/internal/worker"
)

func main() {
	logger := config.NewLogger(slog.LevelInfo)

	cfg, err := config.ParseFlags(os.Args[1:])
	if err != nil {
		logger.Error("failed to parse CLI flags", "err", err)
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(2)
	}

	if cfg.Worker {
		workerCtx, stop := lifecycle.WatchSignals(context.Background())
		defer stop()
		if err := worker.RunWithOptions(workerCtx, os.Stdin, os.Stdout, worker.Options{
			DefaultDataDir: cfg.DataDir,
			Logger:         logger,
		}); err != nil {
			logger.Error("worker exited with error", "err", err)
			os.Exit(1)
		}
		return
	}

	opts := app.NodeOptions{
		Logger:                    logger,
		TCPListenHost:             strings.TrimSpace(os.Getenv("LANSHARE_BIND_HOST")),
		DisableInterfaceBroadcast: os.Getenv("LANSHARE_DISABLE_IFACE_BROADCAST") == "1",
	}

	sigCtx, stopSignals := lifecycle.WatchSignals(context.Background())
	defer stopSignals()

	// A double-click passes no flags and gets a console of its own.
	if cfg.Tray || (len(os.Args) == 1 && tray.OwnConsole()) {
		if err := runDesktop(sigCtx, cfg, opts); err != nil {
			logger.Error("lanshare stopped", "err", err)
			tray.Alert(err.Error())
			os.Exit(1)
		}
		return
	}

	node, err := app.NewNode(cfg, opts)
	if err != nil {
		logger.Error("failed to create lanshare node", "err", err)
		os.Exit(1)
	}

	if err := node.Start(sigCtx); err != nil {
		logger.Error("failed to start lanshare node", "err", err)
		os.Exit(1)
	}

	logger.Info("lanshare ready",
		"peer_id", node.PeerID(),
		"name", node.Config().Name,
		"tcp_port", node.TCPPort(),
		"udp_port", node.UDPPort(),
		"ui_url", "http://"+node.UIAddr(),
	)

	<-sigCtx.Done()
	logger.Info("shutdown signal received; stopping lanshare node")
	if err := node.Stop(); err != nil {
		logger.Error("error stopping lanshare node", "err", err)
		os.Exit(1)
	}
}
