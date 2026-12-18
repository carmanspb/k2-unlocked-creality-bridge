package registration

import "strings"

const AutoBind = "auto"

// Keep the identity independent of the active route and DHCP address.
// Explicit values from an emulator or a previously configured printer win.
func (cfg *Config) printerDefaults(model string, readFile func(string) ([]byte, error)) {
	p := &cfg.Printer
	if p.Model == "" {
		p.Model = map[string]string{"K2Plus": "K2 Plus", "K2Pro": "K2 Pro", "K2": "K2"}[model]
	}
	if p.MAC == "" {
		for _, iface := range []string{"wlan0", "eth0"} {
			data, err := readFile("/sys/class/net/" + iface + "/address")
			if err != nil {
				continue
			}
			mac := strings.ReplaceAll(strings.TrimSpace(string(data)), ":", "")
			if macPattern.MatchString(mac) && mac != "000000000000" {
				p.MAC = mac
				cfg.automaticMAC = true
				break
			}
		}
	}
	if p.FirmwareVersion == "" {
		if data, err := readFile("/etc/k2-unlocked/firmware-version"); err == nil {
			p.FirmwareVersion = strings.TrimSpace(string(data))
		} else {
			p.FirmwareVersion = "K2 Unlocked"
		}
	}
}
