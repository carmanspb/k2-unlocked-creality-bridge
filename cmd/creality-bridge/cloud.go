package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

func runCloud(ctx context.Context, cfg registration.Config, logger *slog.Logger, storage *transferStorage) error {
	backend, err := newMoonraker(cfg.MoonrakerURL)
	if err != nil {
		return err
	}
	backend.storage, backend.temporaryDirectory = storage, cfg.TemporaryDir
	defer backend.client.CloseIdleConnections()
	stopLAN, err := startLAN(ctx, cfg, backend)
	if err != nil {
		return err
	}
	defer stopLAN()
	run, err := prepareCloud(cfg, backend, logger)
	if err != nil {
		return err
	}
	return run(ctx)
}

// Acquire the session and listener before acknowledging a Cloud switch.
func prepareCloud(cfg registration.Config, backend *moonraker, logger *slog.Logger) (func(context.Context) error, error) {
	broker, err := brokerURL(cfg.Cloud)
	if err != nil {
		return nil, err
	}
	token, release, err := registration.OpenSession(&cfg)
	if err != nil {
		return nil, err
	}
	var listener net.Listener
	if cfg.Printer.MediaPort != 0 {
		listener, err = net.Listen("tcp", ":"+strconv.Itoa(cfg.Printer.MediaPort))
		if err != nil {
			release()
			return nil, err
		}
	}
	return func(ctx context.Context) error {
		defer release()
		stopLease := startCameraViewerLease(ctx, cfg, "cloud")
		defer stopLease()
		if listener != nil {
			defer listener.Close()
			media := &http.Server{Handler: backend.serveMedia(cfg.Printer.TimelapseRoot), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 2 * time.Minute}
			defer media.Close()
			go func() { _ = media.Serve(listener) }()
		}
		return serveCloud(ctx, cfg, backend, broker, token, logger)
	}, nil
}

func serveCloud(ctx context.Context, cfg registration.Config, backend *moonraker, broker, token string, logger *slog.Logger) error {
	transfers := newCloudTransfers(cfg.Cloud.DownloadHosts, backend, logger)
	defer transfers.close()
	dispatcher := &rpcDispatcher{backend: backend, cfg: cfg, transfers: transfers, completed: make(map[string]rpcReply)}
	if cfg.Printer.CameraPort != 0 || cfg.Printer.CameraBaseURL != "" || cfg.Cloud.TimelapseUpload || cfg.Cloud.FilePreviews {
		dispatcher.video = newCloudVideo(cfg.Cloud.Region, cfg.Printer.CameraBaseURL)
		dispatcher.video.logger = logger
		mediaTokens := registration.NewMediaTokenStore(cfg, token)
		dispatcher.video.token = mediaTokens.Load()
		dispatcher.video.saveToken = mediaTokens.Save
	}
	if cfg.Cloud.TimelapseUpload || cfg.Cloud.FilePreviews {
		dispatcher.uploader = newTimelapseUploads(cfg, token, backend.client, logger)
		dispatcher.uploader.storage = backend.storage
		backend.timelapseMu.Lock()
		backend.timelapseUploader = dispatcher.uploader
		backend.timelapseMu.Unlock()
		defer func() {
			dispatcher.uploader.close()
			backend.timelapseMu.Lock()
			if backend.timelapseUploader == dispatcher.uploader {
				backend.timelapseUploader = nil
			}
			backend.timelapseMu.Unlock()
		}()
	}

	delay := 5 * time.Second
	for ctx.Err() == nil {
		var readyAt time.Time
		err := cloudSession(ctx, cfg, backend, broker, token, dispatcher, logger, printerStatusInterval, &readyAt)
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, errBackendProfileMismatch) {
			return fmt.Errorf("%w: %s", err, cfg.Printer.BackendProfile)
		}
		if errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword) || errors.Is(err, packets.ErrorRefusedNotAuthorised) {
			return errors.New("Creality Cloud rejected the saved MQTT credentials")
		}
		wait, next := cloudReconnectDelay(delay, readyAt, time.Now())
		delay = next
		logger.Warn("Cloud session interrupted; retrying", "retry_seconds", int(wait/time.Second))
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return nil
}

func cloudReconnectDelay(delay time.Duration, readyAt, now time.Time) (wait, next time.Duration) {
	if !readyAt.IsZero() && now.Sub(readyAt) >= time.Minute {
		delay = 5 * time.Second
	}
	return delay, min(2*delay, 30*time.Second)
}

func cloudSession(ctx context.Context, cfg registration.Config, backend *moonraker, broker, token string, dispatcher *rpcDispatcher, logger *slog.Logger, statusInterval time.Duration, readyAt *time.Time) error {
	ctx, cancel := context.WithCancel(ctx)
	var localIP atomic.Pointer[string]
	options := mqtt.NewClientOptions().AddBroker(broker).
		SetCustomOpenConnectionFn(func(endpoint *url.URL, options mqtt.ClientOptions) (net.Conn, error) {
			dialCtx, stop := context.WithTimeout(ctx, options.ConnectTimeout)
			defer stop()
			dialer := &net.Dialer{}
			var conn net.Conn
			var err error
			switch endpoint.Scheme {
			case "tcp":
				conn, err = dialer.DialContext(dialCtx, "tcp", endpoint.Host)
			case "ssl":
				secure := tls.Dialer{NetDialer: dialer, Config: options.TLSConfig}
				conn, err = secure.DialContext(dialCtx, "tcp", endpoint.Host)
			default:
				return nil, errors.New("unsupported MQTT transport")
			}
			if err == nil {
				ip := conn.LocalAddr().(*net.TCPAddr).IP.String()
				localIP.Store(&ip)
			}
			return conn, err
		}).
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
		})
	client := mqtt.NewClient(options)
	defer client.Disconnect(250)
	defer cancel()
	if err := waitMQTT(ctx, client.Connect()); err != nil {
		return err
	}
	cfg.Printer.IP = *localIP.Load()
	if port := cfg.Printer.MediaPort; port != 0 {
		cfg.Printer.MediaBaseURL = serviceOrigin(cfg.Printer.IP, port)
	}
	if dispatcher.cfg.Printer.MediaBaseURL != cfg.Printer.MediaBaseURL {
		for i := len(dispatcher.order) - 1; i >= 0; i-- {
			if dispatcher.completed[dispatcher.order[i]].readOnly {
				dispatcher.evict(i)
			}
		}
		dispatcher.cfg.Printer.MediaBaseURL = cfg.Printer.MediaBaseURL
	}
	if dispatcher.video != nil && cfg.Printer.CameraPort != 0 {
		dispatcher.video.camera = serviceOrigin(cfg.Printer.IP, cfg.Printer.CameraPort)
	}
	if dispatcher.video != nil && dispatcher.video.camera != "" {
		done := make(chan struct{})
		go func() {
			defer close(done)
			dispatcher.video.run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
	}
	// Keep Moonraker work and QoS acknowledgments out of Paho's message callback.
	const maxQueuedBytes = 256 * 1024
	const maxTopicBytes = 1024
	incoming := make(chan mqtt.Message, 64)
	if cfg.Printer.BackendProfile == "k2-unlocked" {
		dispatcher.statusRefresh = make(chan struct{}, 1)
	}
	var queuedBytes atomic.Int64
	rpcDone := make(chan struct{})
	subscriptionsReady := make(chan struct{})
	var publicationMu sync.Mutex
	catalogIncoming := make(chan mqtt.Message, 8)
	catalogDone := make(chan struct{})
	actionIncoming := make(chan cloudAction, 8)
	actionDone := make(chan struct{})
	processRPC := func(operationCtx context.Context, message mqtt.Message) {
		queuedBytes.Add(-int64(len(message.Topic()) + len(message.Payload())))
		processCloudRPC(ctx, operationCtx, client, message, dispatcher, logger, cancel, &publicationMu)
	}
	go func() {
		defer close(catalogDone)
		select {
		case <-ctx.Done():
			return
		case <-subscriptionsReady:
		}
		for {
			select {
			case <-ctx.Done():
				return
			case message := <-catalogIncoming:
				processRPC(ctx, message)
			}
		}
	}()
	go func() {
		defer close(actionDone)
		select {
		case <-ctx.Done():
			return
		case <-subscriptionsReady:
		}
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-actionIncoming:
				processRPC(job.lease.ctx, job.message)
				job.lease.release()
			}
		}
	}()
	go func() {
		defer close(rpcDone)
		select {
		case <-ctx.Done():
			return
		case <-subscriptionsReady:
		}
		for {
			select {
			case <-ctx.Done():
				return
			case message := <-incoming:
				if !message.Retained() && strings.HasPrefix(message.Topic(), requestPrefix) && actionRPC(message.Payload()) {
					lease, ok := backend.newAction(ctx)
					if !ok {
						rejected, reject := context.WithCancel(ctx)
						reject()
						processRPC(rejected, message)
						continue
					}
					select {
					case actionIncoming <- cloudAction{lease: lease, message: message}:
					default:
						lease.release()
						cancel()
						return
					}
					continue
				}
				if !message.Retained() && strings.HasPrefix(message.Topic(), requestPrefix) && catalogRead(message.Payload()) {
					select {
					case catalogIncoming <- message:
					default:
						cancel()
						return
					}
				} else {
					processRPC(ctx, message)
				}
			}
		}
	}()
	defer func() {
		cancel()
		<-rpcDone
		<-catalogDone
		<-actionDone
		if dispatcher.transfers != nil {
			dispatcher.transfers.resetSession()
		}
	}()
	handleMessage := func(_ mqtt.Client, message mqtt.Message) {
		if len(message.Payload()) > maxRPCBody || len(message.Topic()) > maxTopicBytes {
			cancel()
			return
		}
		size := int64(len(message.Topic()) + len(message.Payload()))
		if queuedBytes.Add(size) > maxQueuedBytes {
			queuedBytes.Add(-size)
			cancel()
			return
		}
		select {
		case incoming <- message:
		default:
			queuedBytes.Add(-size)
			cancel()
		}
	}
	topics := []string{attributesTopic, attributesTopic + "/response/+", requestPrefix + "+", responsePrefix + "+"}
	subscriptions := make([]mqtt.Token, len(topics))
	for i, topic := range topics {
		subscriptions[i] = client.Subscribe(topic, 1, handleMessage)
	}
	for i, subscription := range subscriptions {
		if err := waitMQTT(ctx, subscription); err != nil {
			return err
		}
		qos, exists := subscription.(*mqtt.SubscribeToken).Result()[topics[i]]
		if !exists || qos > 1 {
			return errors.New("Creality Cloud rejected a required MQTT subscription")
		}
	}
	controls := registration.ControlConfig{BackendProfile: cfg.Printer.BackendProfile, PeripheralProfile: cfg.Printer.Controls.PeripheralProfile}
	profile := selectedBackend(controls)
	if controls.BackendProfile != "" {
		controls.PeripheralProfile = profile.CommandsProfile
	}
	dispatcher.mu.Lock()
	dispatcher.cfg.Printer.Controls = controls
	dispatcher.cfg.ChamberHeater = ""
	dispatcher.backendCompatible = false
	dispatcher.mu.Unlock()
	defer func() {
		if lan := backend.lan.Load(); lan != nil {
			lan.mu.Lock()
			lan.cloud = false
			lan.cloudRefresh = nil
			lan.sampled = time.Time{}
			lan.mu.Unlock()
		}
	}()
	*readyAt = time.Now()
	close(subscriptionsReady)
	logger.Info("Creality Cloud MQTT connected", "model", cfg.ModelCode(), "region", cfg.Cloud.Region)

	device := declaration(cfg)
	if dispatcher.video != nil && dispatcher.video.camera != "" {
		device["camera"] = 1
		// Advertise video before a viewer requests a signaling session.
		device["video"] = 1
	}
	lastAttributes := make(map[string]any)
	backendReady := false
	var chamber string
	var limits map[string]backendLimits
	var compatible bool
	lastTelemetry := make(map[string]int)
	var jobPreview cloudJobPreview
	var jobTiming jobStartTiming
	for {
		select {
		case <-dispatcher.statusRefresh:
		default:
		}
		pollStarted := time.Now()
		previousControls, previousChamber, previousCompatible := controls, chamber, compatible
		fanReadbacks := dispatcher.fanReadbacks.Swap(0)
		probe := controls
		probe.NativeCFS = controls.BackendProfile == "" || controls.BackendProfile == "k2-unlocked"
		attrs, telemetry, err := snapshot(ctx, backend, chamber, probe)
		if errors.Is(err, errBackendProfileMismatch) {
			if lan := backend.lan.Load(); lan != nil {
				lan.mu.Lock()
				lan.recordStatus(chamber, nil, nil, err)
				lan.mu.Unlock()
			}
			return err
		}
		compatible = err == nil
		_, controls.NativeCFS = attrs["autoRefill"]
		controls.NativeCFS = probe.NativeCFS && controls.NativeCFS
		if errors.Is(err, errMoonrakerUnavailable) {
			attrs = map[string]any{"connect": 0}
		}
		if err != nil {
			backendReady = false
			limits = nil
			chamber = ""
			controls.MaxSpeedPercent, controls.MaxFlowPercent = 0, 0
		} else if !backendReady {
			limits = configuredBackendLimits(ctx, backend)
			if limits != nil {
				controls.MaxSpeedPercent, controls.MaxFlowPercent = limits["gcode_macro _k2_override_limits"].overrideLimits()
			}
			if _, discovered := limits["gcode_macro _k2_override_limits"]; !discovered && controls.BackendProfile == "" {
				controls.MaxSpeedPercent = cfg.Printer.Controls.MaxSpeedPercent
				controls.MaxFlowPercent = cfg.Printer.Controls.MaxFlowPercent
			}
			for object, field := range map[string]string{profile.Heaters["nozzle"]: "maxNozzleTemp", profile.Heaters["bed"]: "maxBedTemp"} {
				delete(device, field)
				if value := limits[object].MaxTemp; value >= 1 && value <= 1000 {
					device[field] = int(value)
				}
			}
			backendReady = limits != nil
			if found := configuredChamber(limits, profile.Heaters["chamber"]); found != "" {
				report, readings, chamberErr := snapshot(ctx, backend, found, probe)
				if chamberErr == nil {
					chamber = found
					attrs, telemetry = report, readings
					_, controls.NativeCFS = attrs["autoRefill"]
					controls.NativeCFS = probe.NativeCFS && controls.NativeCFS
				} else {
					backendReady = false
				}
			}
		}
		if err == nil {
			backend.reportCFSReadback(ctx, attrs)
		}
		if lan := backend.lan.Load(); lan != nil {
			lan.mu.Lock()
			lan.cloud = true
			lan.cloudRefresh = dispatcher.statusRefresh
			lan.limits = limits
			lan.recordStatus(chamber, attrs, telemetry, err)
			lan.mu.Unlock()
		}
		delete(telemetry, "_lanRemaining")
		delete(telemetry, "_lanTotalLayer")
		delete(telemetry, "_lanHomedAxes")
		reportCloudCFSError(attrs, lastAttributes)
		if controls != previousControls || chamber != previousChamber || compatible != previousCompatible {
			dispatcher.mu.Lock()
			dispatcher.cfg.Printer.Controls = controls
			dispatcher.cfg.ChamberHeater = chamber
			dispatcher.backendCompatible = compatible
			dispatcher.mu.Unlock()
		}
		if err == nil && controls.BackendProfile == "k2-unlocked" {
			jobTiming.add(ctx, backend, attrs, telemetry["printJobTime"], pollStarted)
		}
		if relative, ok := attrs["printFileImg"].(string); ok {
			delete(attrs, "printFileImg")
			if cfg.Printer.MediaBaseURL != "" {
				if image, err := url.JoinPath(cfg.Printer.MediaBaseURL, (&url.URL{Path: relative}).EscapedPath()); err == nil {
					attrs["printFileImg"] = image
				}
			}
		} else if err == nil && cfg.Printer.MediaBaseURL != "" {
			attrs["printFileImg"] = jobPreview.image(ctx, dispatcher, attrs, telemetry["printJobTime"], pollStarted)
		}
		if progress, available := dispatcher.transfers.downloadProgress(); available {
			if telemetry == nil {
				telemetry = make(map[string]int)
			}
			telemetry["dProgress"] = progress
		}
		if attrs != nil {
			maps.Copy(attrs, device)
			if maximum, ok := chamberTargetLimit(limits, chamber); err == nil && ok && maximum > 0 {
				attrs["machine_ptc_exist"] = 1
				attrs["maxBoxTemp"] = maximum
			}
			if dispatcher.video != nil && dispatcher.video.online.Load() {
				attrs["livestream"] = 1
			}
		}
		var delta map[string]int
		for key, value := range telemetry {
			if old, exists := lastTelemetry[key]; !exists || old != value {
				if delta == nil {
					delta = make(map[string]int)
				}
				delta[key] = value
			}
		}
		if active, ok := telemetry["mcu_is_print"]; ok && len(delta) != 0 {
			// Keep the print flag and metrics together on the live telemetry path.
			delta["mcu_is_print"] = active
			delta["printProgress"] = telemetry["printProgress"]
			delta["printJobTime"] = telemetry["printJobTime"]
			delta["printLeftTime"] = telemetry["printLeftTime"]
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
		maps.Copy(lastTelemetry, delta)
		first := len(lastAttributes) == 0
		changed := make(map[string]any)
		for key, value := range attrs {
			if old, exists := lastAttributes[key]; !exists || !equalAttribute(value, old) {
				changed[key] = value
			}
		}
		dispatcher.addFanReadback(fanReadbacks, attrs, changed)
		if len(changed) != 0 {
			body, err := json.Marshal(changed)
			if err != nil {
				return err
			}
			if err := waitMQTT(ctx, client.Publish(attributesTopic, 1, false, body)); err != nil {
				return err
			}
			maps.Copy(lastAttributes, changed)
		}
		if first && len(changed) != 0 {
			logger.Info("Cloud device declaration acknowledged", "model", cfg.ModelCode(), "backend_connected", attrs["connect"] == 1)
		}
		interval := statusInterval
		if backend.cfsReadback.active() {
			interval = min(interval, time.Second)
		}
		if lan := backend.lan.Load(); lan != nil {
			interval = lan.statusInterval(interval)
		}
		if err := waitStatusPoll(ctx, dispatcher.statusRefresh, pollStarted, interval); err != nil {
			return err
		}
	}
}

type cloudJobPreview struct {
	file, localURL, previewID string
	active                    bool
	elapsed                   int
	refreshAt                 time.Time
}

func (p *cloudJobPreview) image(ctx context.Context, d *rpcDispatcher, attrs map[string]any, elapsed int, now time.Time) string {
	file, _ := attrs["print"].(string)
	if file == "" {
		*p = cloudJobPreview{}
		return ""
	}
	state, _ := attrs["state"].(int)
	active := state == jobStates["printing"] || state == jobStates["paused"]
	if file != p.file || (active && (!p.active || elapsed < p.elapsed)) || !now.Before(p.refreshAt) {
		*p = cloudJobPreview{file: file, refreshAt: now.Add(30 * time.Second)}
		if metadata, err := d.backend.gcodeMetadata(ctx, file); err == nil {
			p.localURL = d.previewURL(metadata.thumbnailPath())
			if metadata.Size > 0 && metadata.Modified > 0 {
				p.previewID = mediaRecordID("gcodes", gcodeFile{Path: file, Size: metadata.Size, Modified: metadata.Modified})
			}
		}
	}
	p.active, p.elapsed = active, elapsed
	if active && p.localURL != "" && p.previewID != "" && d.cfg.Cloud.FilePreviews && d.uploader != nil && d.video != nil {
		// Queue the upload without blocking live status or print controls.
		preview := d.uploader.queuePreview(ctx, p.previewID, file, d.video.currentToken(),
			d.uploader.localPreview(p.localURL))
		if preview.URL != "" {
			return preview.URL
		}
	}
	return p.localURL
}

// Resolve the actual start time once per active job. Older Moonraker
// installations may lack history, so retry without adding a hot-path request.
type jobStartTiming struct {
	file    string
	elapsed int
	start   int64
	retryAt time.Time
}

func (j *jobStartTiming) add(ctx context.Context, backend *moonraker, attrs map[string]any, elapsed int, now time.Time) {
	file, _ := attrs["print"].(string)
	state, _ := attrs["state"].(int)
	if state != 1 && state != 5 {
		*j = jobStartTiming{}
		attrs["printStartTime"] = int64(0)
		return
	}
	if file != j.file || elapsed < j.elapsed {
		*j = jobStartTiming{file: file}
	}
	j.elapsed = elapsed
	if j.start == 0 && !now.Before(j.retryAt) {
		j.retryAt = now.Add(30 * time.Second)
		var history struct {
			Jobs []struct {
				Filename, Status string
				Start            float64 `json:"start_time"`
			}
		}
		if backend.fileQuery(ctx, "/server/history/list", url.Values{"limit": {"1"}, "order": {"desc"}}, &history) == nil &&
			len(history.Jobs) == 1 {
			job := history.Jobs[0]
			if job.Filename == file && job.Status == "in_progress" && job.Start >= 1 && job.Start <= float64(now.Unix()+1) {
				j.start = int64(job.Start)
			}
		}
	}
	attrs["printStartTime"] = j.start
}

func waitStatusPoll(ctx context.Context, refresh <-chan struct{}, started time.Time, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	case <-refresh:
		// A burst of adjustments can request one earlier sample. Keep the
		// earliest next poll bounded even when the backend replies quickly.
		delay := min(interval, time.Second-time.Since(started))
		if delay <= 0 {
			return ctx.Err()
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
}

func equalAttribute(a, b any) bool {
	switch value := a.(type) {
	case int:
		other, ok := b.(int)
		return ok && value == other
	case string:
		other, ok := b.(string)
		return ok && value == other
	default:
		return reflect.DeepEqual(a, b)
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

func serviceOrigin(address string, port int) string {
	return "http://" + net.JoinHostPort(address, strconv.Itoa(port))
}

type cloudAction struct {
	lease   *actionLease
	message mqtt.Message
}

func processCloudRPC(ctx, operationCtx context.Context, client mqtt.Client, message mqtt.Message, dispatcher *rpcDispatcher, logger *slog.Logger, cancel context.CancelFunc, publicationMu *sync.Mutex) {
	if ctx.Err() != nil {
		return
	}
	if message.Retained() {
		return
	}
	if message.Topic() == attributesTopic {
		if dispatcher.video != nil {
			dispatcher.video.sharedToken(message.Payload())
		}
		return
	}
	topic, reply, attributes := dispatcher.dispatch(operationCtx, message.Topic(), message.Retained(), message.Payload())
	if topic == "" {
		return
	}
	logCloudWorkflow(logger, message.Payload(), reply, len(attributes))
	publicationMu.Lock()
	defer publicationMu.Unlock()
	for _, publication := range attributes {
		if waitMQTT(ctx, client.Publish(attributesTopic, 1, false, publication)) != nil {
			cancel()
			return
		}
	}
	if waitMQTT(ctx, client.Publish(topic, 1, false, reply)) != nil {
		cancel()
		return
	}
}

func logCloudWorkflow(logger *slog.Logger, body, reply []byte, updates int) {
	if method, params, ok := decodeRPC(body); ok {
		for _, key := range []string{
			"reqGcodeFile", "pFileList", "getElapseInfor", "ctrlVideoFiles", "getVideoFiles",
			"cfsInfo", "cfsList", "boxsInfo", "cId", "cRFIDRefresh", "autoRefill", "feed",
			"nozzleTemp2", "bedTemp2", "boxTemp2", "led",
			"fan", "modelFanPct", "caseFanPct", "auxiliaryFanPct",
			"setFeedratePct", "setFlowratePct",
			"ReqPrinterPara", "deviceInfo", "mac", "macAddress", "jwtToken", "token",
		} {
			if _, exists := params[key]; exists {
				logger.Info("Cloud workflow request", "method", method, "property", key,
					"rejected", bytes.Equal(reply, controlReply(false)), "attribute_updates", updates)
			}
		}
	}
}
