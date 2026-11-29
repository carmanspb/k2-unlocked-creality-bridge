package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const (
	attributesTopic = "v1/devices/me/attributes"
	telemetryTopic  = "v1/devices/me/telemetry"
	requestPrefix   = "v1/devices/me/rpc/request/"
	responsePrefix  = "v1/devices/me/rpc/response/"
)

var errMQTTTimeout = errors.New("MQTT operation timed out")

func brokerURL(cfg registration.CloudConfig) (string, error) {
	host := "mqtt.crealitycloud.com"
	if cfg.Region == "cn" {
		host = "mqtt.crealitycloud.cn"
	}
	switch cfg.MQTTTransport {
	case "tcp":
		return "tcp://" + host + ":1883", nil
	case "tls":
		return "ssl://" + host + ":8883", nil
	default:
		return "", errors.New("set cloud.mqtt_transport explicitly to tcp or tls")
	}
}

func runCloud(ctx context.Context, cfg registration.Config, logger *slog.Logger) error {
	broker, err := brokerURL(cfg.Cloud)
	if err != nil {
		return err
	}
	backend, err := newMoonraker(cfg.MoonrakerURL)
	if err != nil {
		return err
	}
	defer backend.client.CloseIdleConnections()
	token, release, err := registration.OpenSession(cfg)
	if err != nil {
		return err
	}
	defer release()

	dispatcher := &rpcDispatcher{backend: backend, cfg: cfg, completed: make(map[string]rpcReply)}
	for ctx.Err() == nil {
		err := cloudSession(ctx, cfg, backend, broker, token, dispatcher, logger)
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword) || errors.Is(err, packets.ErrorRefusedNotAuthorised) {
			return errors.New("Creality Cloud rejected the saved MQTT credentials")
		}
		logger.Warn("Cloud session interrupted; retrying", "retry_seconds", 5)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	return nil
}

func cloudSession(ctx context.Context, cfg registration.Config, backend *moonraker, broker, token string, dispatcher *rpcDispatcher, logger *slog.Logger) error {
	sessionCtx, cancel := context.WithCancel(ctx)
	disconnected := make(chan struct{}, 1)
	options := mqtt.NewClientOptions().AddBroker(broker).
		SetClientID("K2Unlocked-" + cfg.Printer.MAC).
		SetUsername(token).
		SetProtocolVersion(4).
		SetCleanSession(true).
		SetKeepAlive(30 * time.Second).
		SetConnectTimeout(5 * time.Second).
		SetWriteTimeout(5 * time.Second).
		SetAutoReconnect(false).
		SetConnectRetry(false).
		SetConnectionLostHandler(func(mqtt.Client, error) {
			cancel()
			select {
			case disconnected <- struct{}{}:
			default:
			}
		})
	client := mqtt.NewClient(options)
	defer client.Disconnect(250)
	defer cancel()
	if err := waitMQTT(ctx, client.Connect()); err != nil {
		return err
	}
	if err := waitMQTT(ctx, client.SubscribeMultiple(map[string]byte{
		attributesTopic: 1, attributesTopic + "/response/+": 1,
		requestPrefix + "+": 1, responsePrefix + "+": 1,
	}, func(client mqtt.Client, message mqtt.Message) {
		topic, reply := dispatcher.dispatch(sessionCtx, message.Topic(), message.Retained(), message.Payload())
		if topic != "" && sessionCtx.Err() == nil {
			client.Publish(topic, 1, false, reply)
		}
	})); err != nil {
		return err
	}
	logger.Info("Creality Cloud MQTT connected", "model", cfg.ModelCode(), "region", cfg.Cloud.Region)

	device := declaration(cfg)
	for object, value := range configuredHeaterLimits(ctx, backend) {
		switch object {
		case "extruder":
			device["maxNozzleTemp"] = value
		case "heater_bed":
			device["maxBedTemp"] = value
		}
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var lastAttributes []byte
	var lastTelemetry map[string]int
	for {
		attrs, telemetry, err := snapshot(ctx, backend, cfg.ChamberHeater, cfg.Printer.Controls.PeripheralProfile)
		if err != nil {
			attrs = map[string]any{"connect": 0}
		}
		for key, value := range device {
			attrs[key] = value
		}
		body, err := json.Marshal(attrs)
		if err != nil {
			return err
		}
		first := lastAttributes == nil
		if !bytes.Equal(body, lastAttributes) {
			if err := waitMQTT(ctx, client.Publish(attributesTopic, 1, false, body)); err != nil {
				return err
			}
			lastAttributes = body
		}
		delta := make(map[string]int)
		for key, value := range telemetry {
			if old, exists := lastTelemetry[key]; !exists || old != value {
				delta[key] = value
			}
		}
		if len(delta) != 0 {
			body, err := json.Marshal([]map[string]int{delta})
			if err != nil {
				return err
			}
			if err := waitMQTT(ctx, client.Publish(telemetryTopic, 1, false, body)); err != nil {
				return err
			}
		}
		lastTelemetry = telemetry
		if first {
			logger.Info("Cloud device declaration acknowledged", "model", cfg.ModelCode(), "backend_connected", attrs["connect"] == 1)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-disconnected:
			return errors.New("MQTT connection lost")
		case <-ticker.C:
		}
	}
}

func waitMQTT(ctx context.Context, operation mqtt.Token) error {
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-operation.Done():
		return operation.Error()
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errMQTTTimeout
	}
}
