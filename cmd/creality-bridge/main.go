package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func main() {
	configPath := flag.String("config", "", "path to bridge configuration JSON")
	register := flag.Bool("register", false, "register with Creality Cloud or verify saved credentials")
	run := flag.Bool("run", false, "run the Creality Cloud status service using saved credentials")
	checkBackend := flag.Bool("check-backend", false, "verify the configured Moonraker backend is ready")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if *configPath == "" || flag.NArg() != 0 {
		logger.Error("provide -config with a configuration path")
		os.Exit(2)
	}
	cfg, err := registration.LoadConfig(*configPath)
	if err != nil {
		logger.Error("configuration rejected", "error", err)
		os.Exit(2)
	}
	if !*register && !*checkBackend && !*run {
		logger.Info("configuration valid")
		return
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *checkBackend {
		if err := checkMoonraker(ctx, cfg.MoonrakerURL); err != nil {
			logger.Error("Moonraker check failed", "error", err)
			os.Exit(1)
		}
		logger.Info("Moonraker ready")
	}
	if *register {
		result, err := registration.Register(ctx, cfg)
		if err != nil {
			logger.Error("registration failed", "error", err)
			os.Exit(1)
		}
		logger.Info("registration ready", "result", result, "model", cfg.Printer.Model, "region", cfg.Cloud.Region)
	}
	if *run {
		if err := runCloud(ctx, cfg, logger); err != nil {
			logger.Error("Cloud service stopped", "error", err)
			os.Exit(1)
		}
	}
}
