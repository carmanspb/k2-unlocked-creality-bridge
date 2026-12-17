package registration

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// Reuse the existing setting names and types so both formats share validation.
func parseCFG(data []byte, cfg *Config) error {
	sections := map[string]any{
		"bridge": cfg, "printer": &cfg.Printer, "printer.controls": &cfg.Printer.Controls,
		"lan": &cfg.LAN, "cloud": &cfg.Cloud,
	}
	seen := make(map[string]bool)
	section := ""
	for i, raw := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			if sections[section] == nil || seen[section] {
				return fmt.Errorf("line %d: unknown or repeated section", i+1)
			}
			seen[section] = true
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		name := section + "." + key
		if !ok || sections[section] == nil || seen[name] {
			return fmt.Errorf("line %d: expected a unique key=value inside a section", i+1)
		}
		seen[name] = true
		if err := setSetting(sections[section], key, strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
	}
	if cfg.Cloud.TKFile == "" {
		cfg.Cloud.TKFile = "RespberryKey.tk"
	}
	return nil
}

func setSetting(section any, key, value string) error {
	dst := reflect.ValueOf(section).Elem()
	for i := 0; i < dst.NumField(); i++ {
		if key == "-" || key == "" || dst.Type().Field(i).Tag.Get("json") != key {
			continue
		}
		field := dst.Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString(value)
		case reflect.Int:
			n, err := strconv.ParseInt(value, 10, 32)
			if err != nil {
				return errors.New("expected a decimal integer")
			}
			field.SetInt(n)
		case reflect.Bool:
			if value != "true" && value != "false" {
				return errors.New("expected true or false")
			}
			field.SetBool(value == "true")
		case reflect.Slice:
			if value == "" {
				return nil
			}
			items := strings.Split(value, ",")
			for i := range items {
				items[i] = strings.TrimSpace(items[i])
			}
			field.Set(reflect.ValueOf(items))
		default:
			return errors.New("expected a section")
		}
		return nil
	}
	return errors.New("unknown setting")
}
