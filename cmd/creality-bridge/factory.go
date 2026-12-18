package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"regexp"
	"time"
)

// OpenRC makes this read before dropping privileges. Bridge never needs
// ongoing access to the privileged K2 System socket.
func factoryModel(path string) (string, error) {
	var reply struct{ Result struct{ Model string } }
	if err := readFactoryIdentity(path, "factory.model", &reply); err != nil {
		return "", err
	}
	switch reply.Result.Model {
	case "K2Plus", "K2Pro", "K2":
		return reply.Result.Model, nil
	default:
		return "", errors.New("unsupported printer model")
	}
}

var factorySerialPattern = regexp.MustCompile(`^[0-9a-fA-F]{14}$`)

func factorySerial(path string) (string, error) {
	var reply struct{ Result struct{ Serial string } }
	if err := readFactoryIdentity(path, "factory.serial", &reply); err != nil {
		return "", err
	}
	if !factorySerialPattern.MatchString(reply.Result.Serial) {
		return "", errors.New("invalid factory serial")
	}
	return reply.Result.Serial, nil
}

func readFactoryIdentity(path, method string, reply any) error {
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	if _, err = io.WriteString(conn, `{"version":1,"method":"`+method+`"}`+"\n"); err != nil {
		return err
	}
	return json.NewDecoder(io.LimitReader(conn, 1024)).Decode(reply)
}
