package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

// The private control loop owns all transitions. Both transports share a single
// Moonraker client, but neither owns the lifetime of the other.
type managedBridge struct {
	storage                *transferStorage
	cfg                    registration.Config
	logger                 *slog.Logger
	backend                *moonraker
	modes                  registration.Modes
	stopPrint              func()
	cancelCloud            context.CancelFunc
	cloudDone              chan error
	registrationDiagnostic *registration.ImportDiagnostic
}

type bridgeReply struct {
	registration.Modes
	Registration           registration.Status            `json:"registration"`
	RegistrationDiagnostic *registration.ImportDiagnostic `json:"registration_diagnostic,omitempty"`
	Error                  string                         `json:"error,omitempty"`
}

func (b *managedBridge) start(ctx context.Context, cloud bool) error {
	if b.backend == nil {
		backend, err := newMoonraker(b.cfg.MoonrakerURL)
		if err != nil {
			return err
		}
		backend.storage, backend.temporaryDirectory = b.storage, b.cfg.TemporaryDir
		b.backend = backend
	}
	if !cloud {
		if b.cfg.LAN.Bind == "" {
			return errors.New("missing LAN bind address")
		}
		stop, err := startLAN(ctx, b.cfg, b.backend)
		if err == nil {
			b.stopPrint = stop
		}
		return err
	}
	run, err := prepareCloud(b.cfg, b.backend, b.logger)
	if err != nil {
		return err
	}
	child, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	b.cancelCloud, b.cloudDone = cancel, done
	go func() { done <- run(child) }()
	return nil
}

func (b *managedBridge) releaseIdle() {
	if b.backend != nil && b.stopPrint == nil && b.cloudDone == nil {
		b.backend.client.CloseIdleConnections()
		b.backend = nil
	}
}

func (b *managedBridge) stop(cloud bool) {
	if cloud && b.cloudDone != nil {
		b.cancelCloud()
		<-b.cloudDone
		b.cancelCloud, b.cloudDone = nil, nil
	} else if !cloud && b.stopPrint != nil {
		b.stopPrint()
		b.stopPrint = nil
	}
	b.releaseIdle()
}

func (b *managedBridge) restore(ctx context.Context) error {
	modes, err := registration.LoadModes(b.cfg)
	if err != nil {
		return err
	}
	b.modes = modes
	for _, cloud := range []bool{false, true} {
		if (cloud && !modes.Cloud) || (!cloud && !modes.Print) {
			continue
		}
		if err := b.start(ctx, cloud); err != nil {
			b.logger.Warn("Bridge feature could not start", "cloud", cloud)
			b.releaseIdle()
		}
	}
	return nil
}

func (b *managedBridge) switchMode(ctx context.Context, cloud, enabled bool) string {
	next := b.modes
	running := b.stopPrint != nil
	if cloud {
		next.Cloud = enabled
		running = b.cloudDone != nil
	} else {
		next.Print = enabled
	}
	if enabled && !running {
		if err := b.start(ctx, cloud); err != nil {
			b.releaseIdle()
			if cloud {
				return "cloud_start_failed"
			}
			return "print_start_failed"
		}
	}
	if next != b.modes {
		if err := registration.SaveModes(b.cfg, next); err != nil {
			if enabled && !running {
				b.stop(cloud)
			}
			return "settings_failed"
		}
		b.modes = next
	}
	if !enabled {
		b.stop(cloud)
	}
	return ""
}

func (b *managedBridge) operation(ctx context.Context, cmd string) string {
	switch cmd {
	case "status", "registration.diagnostic":
		return ""
	case "print.on", "print.off":
		return b.switchMode(ctx, false, cmd == "print.on")
	case "cloud.on", "cloud.off":
		return b.switchMode(ctx, true, cmd == "cloud.on")
	case "register":
		if b.cloudDone != nil {
			return "already_registered"
		}
		var diagnostic registration.ImportDiagnostic
		result, err := registration.Register(ctx, b.cfg, &diagnostic)
		if diagnostic.HTTPStatus != 0 {
			b.registrationDiagnostic = &diagnostic
		}
		if err != nil {
			return "registration_failed"
		}
		if result == registration.CleanupNeeded {
			return "cleanup_needed"
		}
		return ""
	case "delete":
		if failure := b.switchMode(ctx, true, false); failure != "" {
			return failure
		}
		if err := registration.DeleteRegistration(b.cfg); err != nil {
			return "delete_failed"
		}
		b.registrationDiagnostic = nil
		return ""
	default:
		return "invalid_request"
	}
}

func (b *managedBridge) handle(ctx context.Context, cmd string) bridgeReply {
	select {
	case err := <-b.cloudDone:
		b.cancelCloud()
		b.cloudDone, b.cancelCloud = nil, nil
		b.releaseIdle()
		if err != nil {
			b.logger.Warn("Cloud worker stopped")
		}
	default:
	}
	failure := b.operation(ctx, cmd)
	status, err := registration.RegistrationStatus(b.cfg)
	if failure == "" {
		switch {
		case err != nil:
			failure = "credentials_invalid"
		case b.modes.Print && b.stopPrint == nil:
			failure = "print_start_failed"
		case b.modes.Cloud && b.cloudDone == nil:
			failure = "cloud_start_failed"
		}
	}
	reply := bridgeReply{Modes: registration.Modes{Print: b.stopPrint != nil, Cloud: b.cloudDone != nil}, Registration: status, Error: failure}
	if cmd == "registration.diagnostic" {
		reply.RegistrationDiagnostic = b.registrationDiagnostic
	}
	return reply
}
