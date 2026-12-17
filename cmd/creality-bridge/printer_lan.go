package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

// The printer uses Ethernet when both interfaces have a private IPv4 address.
// Ignore loopback, public addresses, and unrelated interfaces.
func printerIPv4(lookup func(string) ([]net.Addr, error)) string {
	for _, name := range []string{"eth0", "wlan0"} {
		addresses, err := lookup(name)
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if ip, ok := address.(*net.IPNet); ok && ip.IP.To4() != nil && ip.IP.IsPrivate() {
				return ip.IP.String()
			}
		}
	}
	return ""
}

func activePrinterIP() string {
	return printerIPv4(func(name string) ([]net.Addr, error) {
		iface, err := net.InterfaceByName(name)
		if err != nil || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagRunning == 0 {
			return nil, err
		}
		return iface.Addrs()
	})
}

// Subscribe before inspecting addresses so DHCP during startup cannot be missed.
// Closing the nonblocking file wakes the reader without a polling timer.
func addressEvents() (*os.File, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, syscall.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	const linkAndIPv4 = 1 | 0x10 // RTMGRP_LINK | RTMGRP_IPV4_IFADDR
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: linkAndIPv4}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "printer-address-events"), nil
}

func watchPrinterLAN(ctx context.Context, cfg registration.Config, backend *moonraker) (func(), error) {
	events, err := addressEvents()
	if err != nil {
		return nil, err
	}
	return followPrinterLAN(events, activePrinterIP, func(ip string) (func(), error) {
		local := cfg
		local.LAN.Bind = ip
		// nginx forwards Print HTTP to loopback. WebSocket, camera and mDNS
		// use the selected LAN address directly.
		return startLANAt(ctx, local, backend, "127.0.0.1")
	})
}

func followPrinterLAN(events *os.File, address func() string, start func(string) (func(), error)) (func(), error) {
	var current string
	var stop func()
	update := func() error {
		ip := address()
		if ip == current {
			return nil
		}
		if stop != nil {
			stop()
			stop = nil
			current = ""
		}
		if ip == "" {
			return nil
		}
		closeLAN, err := start(ip)
		if err != nil {
			return err
		}
		current, stop = ip, closeLAN
		return nil
	}
	if err := update(); err != nil {
		events.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if stop != nil {
				stop()
			}
		}()
		var buf [4096]byte
		var retry time.Duration
		for {
			_, err := events.Read(buf[:])
			if err != nil && !errors.Is(err, syscall.ENOBUFS) && !errors.Is(err, os.ErrDeadlineExceeded) {
				return
			}
			if err := update(); err != nil {
				// A busy port becoming available produces no address event.
				// Bound the backoff and keep shutdown interruptible via Close.
				if retry == 0 {
					slog.Warn("Creality Print could not bind after a network change, retrying")
					retry = time.Second
				} else {
					retry = min(2*retry, 30*time.Second)
				}
				if events.SetReadDeadline(time.Now().Add(retry)) != nil {
					return
				}
			} else if retry != 0 {
				retry = 0
				if events.SetReadDeadline(time.Time{}) != nil {
					return
				}
			}
		}
	}()
	return func() { events.Close(); <-done }, nil
}
