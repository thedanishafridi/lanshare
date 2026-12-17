package main

import (
	"fmt"
	"log/slog"
	"os"

	"lanshare/internal/config"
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
		logger.Info("lanshare worker mode initialized (runtime wired in upcoming prompt)")
		return
	}

	if err := cfg.Dirs.Ensure(); err != nil {
		logger.Error("failed to initialize data directories", "data_dir", cfg.DataDir, "err", err)
		os.Exit(1)
	}

	logger.Info("lanshare node configuration loaded",
		"name", cfg.Name,
		"port", cfg.Port,
		"discovery_port", cfg.DiscoveryPort,
		"ui_addr", cfg.UIAddr,
		"data_dir", cfg.Dirs.Root,
		"static_peers", len(cfg.Peers),
	)
}
