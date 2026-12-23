package registration

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Config describes the device identity and the local paths used for registration.
type Config struct {
	automaticMAC  bool
	keyDirectory  string        // CFG registration discovers a key only when no credentials exist.
	LAN           LANConfig     `json:"lan"`
	Printer       PrinterConfig `json:"printer"`
	Cloud         CloudConfig   `json:"cloud"`
	TemporaryDir  string        `json:"temporary_directory"`
	StateDir      string        `json:"state_directory"`
	MoonrakerURL  string        `json:"moonraker_url"`
	ChamberHeater string        `json:"chamber_heater"`
}

type LANConfig struct {
	Bind          string `json:"bind"`
	Discovery     bool   `json:"discovery"`
	DiscoveryOnly bool   `json:"discovery_only"`
	Camera        bool   `json:"camera"`
	ReadOnly      bool   `json:"read_only"`
	HTTPPort      int    `json:"http_port"`
	UploadDir     string `json:"upload_directory"`
}

func (lan LANConfig) InfoPort() int {
	if lan.HTTPPort == 0 {
		return 80
	}
	return lan.HTTPPort
}

type PrinterConfig struct {
	BackendProfile  string        `json:"backend_profile"`
	CommandsProfile string        `json:"commands_profile"`
	CameraPort      int           `json:"camera_port"`
	CameraBaseURL   string        `json:"camera_base_url"`
	TimelapseRoot   string        `json:"timelapse_root"`
	MediaPort       int           `json:"media_port"`
	MediaBaseURL    string        `json:"media_base_url"`
	Controls        ControlConfig `json:"controls"`
	Model           string        `json:"model"`
	MAC             string        `json:"mac"`
	IP              string        `json:"ip"`
	FirmwareVersion string        `json:"firmware_version"`
}

type ControlConfig struct {
	BackendProfile    string `json:"-"`
	NativeCFS         bool   `json:"native_cfs"`
	CFSModel          string `json:"cfs_model"`
	PeripheralProfile string `json:"peripheral_profile"`
	MaxSpeedPercent   int    `json:"max_speed_percent"`
	MaxFlowPercent    int    `json:"max_flow_percent"`
}

type CloudConfig struct {
	FileRename      bool     `json:"file_rename"`
	FilePreviews    bool     `json:"file_previews"`
	TimelapseUpload bool     `json:"timelapse_upload"`
	Region          string   `json:"region"`
	TKFile          string   `json:"tk_file"`
	MQTTTransport   string   `json:"mqtt_transport"`
	DownloadHosts   []string `json:"download_hosts"`
}

const maxInputSize = 64 * 1024

var downloadHostname = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)

var mediaRootPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var macPattern = regexp.MustCompile(`^[0-9A-Fa-f]{12}$`)

func LoadConfig(path string) (Config, error) {
	return loadConfig(path, os.Getenv("K2_BRIDGE_MODEL"), os.ReadFile)
}

func loadConfig(path, factoryModel string, readFile func(string) ([]byte, error)) (Config, error) {
	var cfg Config
	data, err := readRegularFile(path, false)
	if err != nil {
		return cfg, errors.New("could not read configuration file")
	}
	if strings.EqualFold(filepath.Ext(path), ".cfg") {
		err = parseCFG(data, &cfg)
		cfg.keyDirectory = filepath.Dir(path)
		// Earlier CFG templates included a fixed filename. Only JSON uses it now.
		cfg.Cloud.TKFile = ""
		if err == nil && cfg.Printer.BackendProfile == "k2-unlocked" {
			cfg.printerDefaults(factoryModel, readFile)
		}
	} else {
		err = parseLegacyJSON(data, &cfg)
	}
	if err != nil {
		return Config{}, err
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	if cfg.Printer.CommandsProfile != "" {
		cfg.Printer.Controls.PeripheralProfile = cfg.Printer.CommandsProfile
	}
	cfg.Printer.Controls.BackendProfile = cfg.Printer.BackendProfile
	base := filepath.Dir(path)
	if cfg.keyDirectory == "" && !filepath.IsAbs(cfg.Cloud.TKFile) {
		cfg.Cloud.TKFile = filepath.Join(base, cfg.Cloud.TKFile)
	}
	if !filepath.IsAbs(cfg.StateDir) {
		cfg.StateDir = filepath.Join(base, cfg.StateDir)
	}
	if cfg.TemporaryDir == "" {
		cfg.TemporaryDir = filepath.Join(cfg.StateDir, "tmp")
	} else if !filepath.IsAbs(cfg.TemporaryDir) {
		cfg.TemporaryDir = filepath.Join(base, cfg.TemporaryDir)
	}
	if cfg.LAN.UploadDir == "" {
		cfg.LAN.UploadDir = cfg.TemporaryDir
	} else if !filepath.IsAbs(cfg.LAN.UploadDir) {
		cfg.LAN.UploadDir = filepath.Join(base, cfg.LAN.UploadDir)
	}
	return cfg, nil
}

func parseLegacyJSON(data []byte, cfg *Config) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(cfg); err != nil {
		return errors.New("invalid configuration JSON or unknown setting")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("configuration must contain one JSON object")
	}
	return nil
}

func (cfg Config) validate() error {
	if cfg.LAN.Bind != "" {
		ip, err := netip.ParseAddr(cfg.LAN.Bind)
		if cfg.LAN.Bind != AutoBind && (err != nil || !ip.Is4() || (!ip.IsPrivate() && !ip.IsLoopback())) {
			return errors.New("lan.bind must be auto or a private or loopback IPv4 address")
		}
		if cfg.LAN.HTTPPort < 0 || cfg.LAN.HTTPPort > 65535 {
			return errors.New("lan.http_port must be 1..65535 when set")
		}
		if cfg.Printer.MediaPort == cfg.LAN.InfoPort() || (!cfg.LAN.DiscoveryOnly && cfg.Printer.MediaPort == 9999) {
			return errors.New("printer.media_port conflicts with a Creality Print LAN listener")
		}
	} else if cfg.LAN.Camera || cfg.LAN.Discovery || cfg.LAN.DiscoveryOnly || cfg.LAN.ReadOnly || cfg.LAN.HTTPPort != 0 {
		return errors.New("LAN settings require lan.bind")
	}

	if cfg.LAN.Camera && (cfg.LAN.DiscoveryOnly ||
		(cfg.Printer.CameraBaseURL == "" && cfg.Printer.CameraPort == 0) ||
		cfg.LAN.InfoPort() == 8000 || cfg.Printer.CameraPort == 8000 || cfg.Printer.MediaPort == 8000) {
		return errors.New("lan.camera requires an enabled Device view, a camera service, and an available TCP port 8000")
	}
	if modelCode(cfg.Printer.Model) == "" {
		return errors.New("printer.model must be K2 Plus, K2 Pro, K2, or the corresponding model code")
	}
	if !macPattern.MatchString(cfg.Printer.MAC) {
		return errors.New("printer.mac must contain 12 hexadecimal digits without separators")
	}
	if !validText(cfg.Printer.FirmwareVersion, 128) {
		return errors.New("printer.firmware_version must be a nonempty printable value")
	}
	if apiHost(cfg.Cloud.Region) == "" {
		return errors.New("cloud.region must be global or cn")
	}
	if cfg.keyDirectory == "" && strings.TrimSpace(cfg.Cloud.TKFile) == "" {
		return errors.New("cloud.tk_file is required for JSON configuration")
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		return errors.New("state_directory is required")
	}
	if cfg.Cloud.MQTTTransport != "" && cfg.Cloud.MQTTTransport != "tcp" && cfg.Cloud.MQTTTransport != "tls" {
		return errors.New("cloud.mqtt_transport must be tcp or tls")
	}
	if cfg.ChamberHeater != "" && !regexp.MustCompile(`^heater_generic [A-Za-z0-9_-]+$`).MatchString(cfg.ChamberHeater) {
		return errors.New("chamber_heater must name a Moonraker heater_generic object")
	}
	if len(cfg.Cloud.DownloadHosts) > 32 {
		return errors.New("cloud.download_hosts accepts at most 32 exact hostnames")
	}
	for _, host := range cfg.Cloud.DownloadHosts {
		if len(host) > 253 || !downloadHostname.MatchString(host) {
			return errors.New("cloud.download_hosts must contain lowercase dotted DNS names without ports or wildcards")
		}
	}
	if cfg.Printer.MediaPort < 0 || cfg.Printer.MediaPort > 65535 || (cfg.Printer.MediaPort != 0 && cfg.Printer.MediaBaseURL != "") {
		return errors.New("printer.media_port must be 1..65535 when set and cannot be combined with printer.media_base_url")
	}
	hasMedia := cfg.Printer.MediaPort != 0 || cfg.Printer.MediaBaseURL != ""
	if cfg.Cloud.FilePreviews && !hasMedia {
		return errors.New("cloud.file_previews requires printer.media_port or printer.media_base_url")
	}
	if cfg.Cloud.TimelapseUpload && cfg.Printer.TimelapseRoot == "" {
		return errors.New("cloud.timelapse_upload requires printer.timelapse_root")
	}
	if cfg.Printer.TimelapseRoot != "" && (!mediaRootPattern.MatchString(cfg.Printer.TimelapseRoot) || !hasMedia) {
		return errors.New("printer.timelapse_root requires a simple Moonraker root name and a media port or base URL")
	}
	if cfg.Printer.CameraPort < 0 || cfg.Printer.CameraPort > 65535 || (cfg.Printer.CameraPort != 0 && cfg.Printer.CameraBaseURL != "") {
		return errors.New("printer.camera_port must be 1..65535 when set and cannot be combined with printer.camera_base_url")
	}
	if cfg.Printer.CameraBaseURL != "" {
		camera, err := url.Parse(cfg.Printer.CameraBaseURL)
		if err != nil || (camera.Scheme != "http" && camera.Scheme != "https") || camera.User != nil ||
			(camera.Path != "" && camera.Path != "/") || camera.RawQuery != "" || camera.ForceQuery || camera.Fragment != "" || !validServicePort(camera) {
			return errors.New("printer.camera_base_url must be a same-host HTTP or HTTPS origin with a valid port")
		}
		address, err := netip.ParseAddr(camera.Hostname())
		if err != nil || address.Zone() != "" || (!address.Unmap().IsLoopback() && !address.Unmap().IsPrivate()) {
			return errors.New("printer.camera_base_url must use a loopback or private IP address")
		}
	}
	controls := cfg.Printer.Controls
	if controls.CFSModel != "" && !validText(controls.CFSModel, 64) {
		return errors.New("printer.controls.cfs_model must be a printable accessory model")
	}
	switch cfg.Printer.BackendProfile {
	case "", "stock-k2", "k2-unlocked":
	default:
		return errors.New("printer.backend_profile must be stock-k2 or k2-unlocked")
	}
	if cfg.Printer.BackendProfile != "" && (cfg.Printer.CommandsProfile != "" || controls.PeripheralProfile != "") {
		return errors.New("printer.backend_profile cannot be combined with a legacy commands profile")
	}
	switch cfg.Printer.CommandsProfile {
	case "", "stock-k2", "native-k2":
	default:
		return errors.New("printer.commands_profile must be stock-k2 or native-k2")
	}
	if cfg.Printer.CommandsProfile != "" && controls.PeripheralProfile != "" && cfg.Printer.CommandsProfile != controls.PeripheralProfile {
		return errors.New("printer.commands_profile conflicts with the legacy printer.controls.peripheral_profile")
	}
	switch controls.PeripheralProfile {
	case "", "stock-k2", "native-k2":
	default:
		return errors.New("printer.controls.peripheral_profile must be stock-k2 or native-k2")
	}
	if controls.MaxSpeedPercent < 0 || controls.MaxSpeedPercent > 300 ||
		controls.MaxFlowPercent < 0 || controls.MaxFlowPercent > 200 {
		return errors.New("printer.controls override limits must be within 0–300 for speed and 0–200 for flow")
	}
	for key, value := range map[string]string{"moonraker_url": cfg.MoonrakerURL, "printer.media_base_url": cfg.Printer.MediaBaseURL} {
		if value == "" {
			continue
		}
		base, err := url.Parse(value)
		if err != nil || (base.Scheme != "http" && base.Scheme != "https") ||
			base.Hostname() == "" || base.User != nil || base.RawQuery != "" ||
			base.ForceQuery || base.Fragment != "" || !validServicePort(base) {
			return errors.New(key + " must be an HTTP or HTTPS base URL with a valid port and no credentials, query, or fragment")
		}
	}
	return nil
}

func validServicePort(base *url.URL) bool {
	if strings.HasSuffix(base.Host, ":") {
		return false
	}
	if base.Port() == "" {
		return true
	}
	port, err := strconv.ParseUint(base.Port(), 10, 16)
	return err == nil && port != 0
}

func modelCode(model string) string {
	switch model {
	case "K2 Plus", "F008":
		return "F008"
	case "K2 Pro", "F012":
		return "F012"
	case "K2", "F021":
		return "F021"
	}
	return ""
}

func apiHost(region string) string {
	switch region {
	case "global":
		return "api.crealitycloud.com"
	case "cn":
		return "api.crealitycloud.cn"
	}
	return ""
}

func validText(value string, maxLength int) bool {
	if len(value) == 0 || len(value) > maxLength || strings.TrimSpace(value) != value {
		return false
	}
	for _, c := range value {
		if c < 32 || c > 126 {
			return false
		}
	}
	return true
}

// readRegularFile opens without following a final symlink or blocking on a FIFO.
func readRegularFile(path string, private bool) ([]byte, error) {
	file, err := openFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || (private && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("expected a regular file with appropriate permissions")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxInputSize+1))
	if err != nil || len(data) == 0 || len(data) > maxInputSize {
		return nil, errors.New("file is empty, unreadable, or too large")
	}
	return data, nil
}

func (p PrinterConfig) FormattedMAC() string {
	address, _ := hex.DecodeString(p.MAC)
	return strings.ToUpper(net.HardwareAddr(address).String())
}

// CloudSerial is the bridge identity advertised separately from the factory serial.
func (p PrinterConfig) CloudSerial() string {
	return "K2U-" + strings.ToUpper(p.MAC)
}
