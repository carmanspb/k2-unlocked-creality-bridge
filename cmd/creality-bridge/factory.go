package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

// OpenRC makes this read before dropping privileges. Bridge never needs
// ongoing access to the privileged K2 System socket.
func factoryModel(path string) (string, error) {
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return "", err
	}
	if _, err = io.WriteString(conn, `{"version":1,"method":"factory.model"}`+"\n"); err != nil {
		return "", err
	}
	var reply struct{ Result struct{ Model string } }
	if err = json.NewDecoder(io.LimitReader(conn, 1024)).Decode(&reply); err != nil {
		return "", err
	}
	switch reply.Result.Model {
	case "K2Plus", "K2Pro", "K2":
		return reply.Result.Model, nil
	default:
		return "", errors.New("unsupported printer model")
	}
}
