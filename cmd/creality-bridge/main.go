package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

func main() {
	factory := flag.Bool("factory-model", false, "read the model for OpenRC without loading the configuration")
	configPath := flag.String("config", "", "path to bridge configuration CFG (legacy JSON supported)")
	register := flag.Bool("register", false, "register with Creality Cloud or verify saved credentials")
	managed := flag.Bool("managed", false, "run independent Creality Print and Cloud services with local touchscreen controls")
	run := flag.Bool("run", false, "run the Creality Cloud status service using saved credentials")
	lanOnly := flag.Bool("lan-only", false, "run Creality Print LAN service without connecting to Creality Cloud")
	checkBackend := flag.Bool("check-backend", false, "verify the configured Moonraker backend is ready")
	checkCamera := flag.Bool("check-camera", false, "verify the configured camera signaling API")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if *factory {
		model, err := factoryModel("/run/k2-unlocked/system.sock")
		if err != nil {
			logger.Error("cannot read printer model from K2 System")
			os.Exit(1)
		}
		os.Stdout.WriteString(model + "\n")
		return
	}
	if *configPath == "" || flag.NArg() != 0 {
		logger.Error("provide -config with a configuration path")
		os.Exit(2)
	}
	cfg, err := registration.LoadConfig(*configPath)
	if err != nil {
		logger.Error("configuration rejected", "error", err)
		os.Exit(2)
	}
	if *managed && (*register || *run || *lanOnly || *checkBackend || *checkCamera) {
		logger.Error("-managed cannot be combined with other actions")
		os.Exit(2)
	}
	if !*managed && !*register && !*checkBackend && !*checkCamera && !*run && !*lanOnly {
		logger.Info("configuration valid")
		return
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var storage *transferStorage
	if *managed || *run || *lanOnly {
		storage, err = openTransferStorage(cfg)
		if err != nil {
			logger.Error("temporary transfer storage unavailable", "error", err)
			os.Exit(1)
		}
		defer storage.close()
	}
	if *managed {
		b := managedBridge{cfg: cfg, logger: logger, storage: storage}
		if err := b.serve(ctx, managementPath); err != nil {
			logger.Error("managed Bridge stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if *checkBackend {
		if err := checkMoonraker(ctx, cfg); err != nil {
			logger.Error("Moonraker check failed", "error", err)
			os.Exit(1)
		}
		logger.Info("Moonraker ready")
	}
	if *checkCamera {
		base, err := configuredCameraOrigin(ctx, cfg)
		if err != nil {
			logger.Error("camera address check failed", "error", err)
			os.Exit(1)
		}
		_, capabilities, err := cameraSignalEndpoint(ctx, base)
		if err != nil {
			logger.Error("camera check failed", "error", err)
			os.Exit(1)
		}
		logger.Info("camera signaling API ready", "version", capabilities.Version,
			"answerer", capabilities.Answerer, "offerer", capabilities.Offerer, "local_turn", capabilities.LocalTURN)
	}
	if *register {
		result, err := registration.Register(ctx, cfg, nil)
		if err != nil {
			logger.Error("registration failed", "error", err)
			os.Exit(1)
		}
		logger.Info("registration ready", "result", result, "model", cfg.Printer.Model, "region", cfg.Cloud.Region)
	}
	if *lanOnly {
		if *run || cfg.LAN.Bind == "" {
			logger.Error("-lan-only requires lan.bind and cannot be combined with -run")
			os.Exit(2)
		}
		backend, err := newMoonraker(cfg.MoonrakerURL)
		if err != nil {
			logger.Error("Moonraker configuration rejected", "error", err)
			os.Exit(1)
		}
		backend.storage, backend.temporaryDirectory = storage, cfg.TemporaryDir
		defer backend.client.CloseIdleConnections()
		stop, err := startLAN(ctx, cfg, backend)
		if err != nil {
			logger.Error("LAN service stopped", "error", err)
			os.Exit(1)
		}
		defer stop()
		<-ctx.Done()
	}
	if *run {
		if err := runCloud(ctx, cfg, logger, storage); err != nil {
			logger.Error("Cloud service stopped", "error", err)
			os.Exit(1)
		}
	}
}

func configuredCameraOrigin(ctx context.Context, cfg registration.Config) (string, error) {
	if cfg.Printer.CameraPort == 0 {
		return cfg.Printer.CameraBaseURL, nil
	}
	broker, err := brokerURL(cfg.Cloud)
	if err != nil {
		return "", err
	}
	endpoint, err := url.Parse(broker)
	if err != nil {
		return "", err
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", endpoint.Host)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return serviceOrigin(conn.LocalAddr().(*net.TCPAddr).IP.String(), cfg.Printer.CameraPort), nil
}
