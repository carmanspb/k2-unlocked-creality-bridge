package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const managementPath = "/run/k2-unlocked/creality-bridge/control.sock"

func privateListener(path string) (*net.UnixListener, error) {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() {
		return nil, errors.New("Bridge runtime directory must be private")
	}
	// OpenRC assigns the touchscreen group to this setgid directory.
	// Permit traversal only, so clients cannot replace the socket.
	mode := os.FileMode(0600)
	if dir.Mode().Perm() == 0710 && dir.Mode()&os.ModeSetgid != 0 {
		mode = 0660
	} else if dir.Mode().Perm() != 0700 {
		return nil, errors.New("unexpected Bridge runtime permissions")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("unexpected Bridge control path")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, errors.New("Bridge control socket already active")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func (b *managedBridge) serve(ctx context.Context, path string) error {
	listener, err := privateListener(path)
	if err != nil {
		return err
	}
	defer listener.Close()
	closeOnStop := context.AfterFunc(ctx, func() { listener.Close() })
	defer closeOnStop()
	if err := b.restore(ctx); err != nil {
		return err
	}
	defer b.stop(false)
	defer b.stop(true)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		b.exchange(ctx, conn)
	}
}

func (b *managedBridge) exchange(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	if conn.SetReadDeadline(time.Now().Add(time.Second)) != nil {
		return
	}
	line, err := bufio.NewReaderSize(conn, 64).ReadSlice('\n')
	if err != nil || ctx.Err() != nil {
		return
	}
	reply := b.handle(ctx, string(line[:len(line)-1]))
	if conn.SetWriteDeadline(time.Now().Add(time.Second)) == nil {
		_ = json.NewEncoder(conn).Encode(reply)
	}
}
