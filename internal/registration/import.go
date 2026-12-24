package registration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// CloudUserAgent identifies the compatible client for Creality HTTP requests.
const CloudUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36"

const importPath = "/api/cxy/v2/device/user/importDevice"

type Result string

const (
	Registered    Result = "registered"
	CleanupNeeded Result = "registered_key_cleanup_needed"
	Reused        Result = "credentials_reused"
)

// ImportDiagnostic holds a redacted registration reply in memory.
type ImportDiagnostic struct {
	SentMAC    string          `json:"sent_mac"`
	HTTPStatus int             `json:"http_status"`
	Response   json.RawMessage `json:"response,omitempty"`
}

// Register imports the configured TK key once and reuses matching saved credentials.
func Register(ctx context.Context, cfg Config, diagnostic *ImportDiagnostic) (Result, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	return register(ctx, cfg, &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, diagnostic)
}

func register(ctx context.Context, cfg Config, client *http.Client, diagnostic *ImportDiagnostic) (Result, error) {
	if err := cfg.validate(); err != nil {
		return "", err
	}
	unlock, err := lockDirectory(cfg.StateDir)
	if err != nil {
		return "", err
	}
	defer unlock()

	savedToken, err := loadCredentials(&cfg)
	if err != nil {
		return "", err
	}
	if savedToken != "" {
		return Reused, nil
	}
	path, err := cfg.registrationKeyPath()
	if err != nil {
		return "", err
	}
	original, _ := os.Lstat(path)
	data, err := readRegularFile(path, false)
	if err != nil {
		return "", errors.New("could not read the exported TK file")
	}
	key, err := readTK(data)
	if err != nil {
		return "", err
	}
	result, err := importModel(ctx, cfg, key, client, diagnostic)
	if err != nil {
		return "", err
	}
	if err := saveCredentials(cfg, result); err != nil {
		return "", errors.New("Cloud accepted registration but credentials could not be saved reliably; verify device and local state before retrying")
	}
	saved, err := loadCredentials(&cfg)
	if err != nil || saved != result.Token {
		return "", errors.New("could not verify saved Cloud credentials")
	}
	if cfg.keyDirectory != "" && !removeImportedKey(path, original, data) {
		return CleanupNeeded, nil
	}
	return Registered, nil
}

func (cfg Config) registrationKeyPath() (string, error) {
	if cfg.keyDirectory == "" {
		return cfg.Cloud.TKFile, nil
	}
	entries, err := os.ReadDir(cfg.keyDirectory)
	if err != nil {
		return "", errors.New("could not list the Bridge configuration directory")
	}
	var key string
	for _, entry := range entries {
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".tk") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", errors.New("could not inspect a TK file beside the Bridge configuration")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if key != "" {
			return "", errMultipleKeys
		}
		key = filepath.Join(cfg.keyDirectory, entry.Name())
	}
	if key == "" {
		return "", errNoKey
	}
	return key, nil
}

func readTK(data []byte) (string, error) {
	if !utf8.Valid(data) {
		return "", errors.New("TK file must contain UTF-8 text")
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	var key string
	var lines, candidates int
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines++
		if strings.Count(line, ".") == 2 {
			candidates++
			key = line
		} else if lines == 1 {
			key = line
		}
	}
	if candidates > 1 || (candidates == 0 && lines != 1) || !validText(key, 4096) ||
		strings.ContainsRune(key, ' ') || strings.HasPrefix(key, "{") || strings.HasPrefix(key, "[") ||
		strings.HasPrefix(key, "http://") || strings.HasPrefix(key, "https://") {
		return "", errors.New("TK file does not contain one supported key")
	}
	return key, nil
}

type modelRegistration struct {
	Token                    string
	MACMatches, ModelMatches *bool
}

func identityMatches(primary, fallback json.RawMessage, matches func(string) bool) *bool {
	if primary == nil {
		primary = fallback
	}
	var value *string
	if json.Unmarshal(primary, &value) != nil || value == nil {
		return nil
	}
	result := matches(*value)
	return &result
}

func importModel(ctx context.Context, cfg Config, key string, client *http.Client, diagnostic *ImportDiagnostic) (modelRegistration, error) {
	body, err := json.Marshal(struct {
		MAC        string `json:"mac"`
		MACAddress string `json:"macAddress"`
		IoTType    int    `json:"iotType"`
		DeviceName string `json:"deviceName"`
	}{MAC: cfg.Printer.MAC, MACAddress: cfg.Printer.MAC, IoTType: 1, DeviceName: modelCode(cfg.Printer.Model)})
	if err != nil {
		return modelRegistration{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://"+apiHost(cfg.Cloud.Region)+importPath, bytes.NewReader(body))
	if err != nil {
		return modelRegistration{}, errors.New("could not prepare Cloud registration request")
	}
	var requestID [16]byte
	if _, err := rand.Read(requestID[:]); err != nil {
		return modelRegistration{}, errors.New("could not generate registration request ID")
	}
	// These compatibility headers are specific to the model-selecting import.
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", CloudUserAgent)
	req.Header["__CXY_JWTOKEN_"] = []string{key}
	req.Header["__CXY_OS_VER_"] = []string{"v0.0.1"}
	req.Header["_CXY_OS_LANG_"] = []string{"1"}
	req.Header["__CXY_PLATFORM_"] = []string{"5"}
	req.Header["__CXY_DUID_"] = []string{"234"}
	req.Header["__CXY_APP_ID_"] = []string{"creality_model"}
	req.Header["__CXY_REQUESTID_"] = []string{hex.EncodeToString(requestID[:])}

	resp, err := client.Do(req)
	if err != nil {
		return modelRegistration{}, errors.New("Cloud registration request failed; verify device state before retrying")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxInputSize+1))
	if diagnostic != nil {
		*diagnostic = ImportDiagnostic{SentMAC: cfg.Printer.MAC, HTTPStatus: resp.StatusCode}
		if err == nil && len(data) <= maxInputSize {
			diagnostic.Response = redactImportResponse(data)
		}
	}
	if resp.StatusCode != http.StatusOK {
		return modelRegistration{}, fmt.Errorf("Cloud registration returned HTTP %d", resp.StatusCode)
	}
	if err != nil || len(data) > maxInputSize {
		return modelRegistration{}, errors.New("could not read Cloud registration response")
	}
	var reply struct {
		Code   *int `json:"code"`
		Result struct {
			Token                                string `json:"tbToken"`
			MAC, MACAddress, Model, PrinterModel json.RawMessage
		} `json:"result"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Code == nil {
		return modelRegistration{}, errors.New("Cloud registration returned an invalid response")
	}
	if *reply.Code != 0 {
		return modelRegistration{}, fmt.Errorf("Cloud rejected registration with code %d", *reply.Code)
	}
	if !validText(reply.Result.Token, 4096) {
		return modelRegistration{}, errors.New("Cloud registration did not provide usable credentials")
	}
	return modelRegistration{
		Token: reply.Result.Token,
		MACMatches: identityMatches(reply.Result.MACAddress, reply.Result.MAC, func(value string) bool {
			normalized := strings.NewReplacer(":", "", "-", "", ".", "").Replace(value)
			return strings.EqualFold(normalized, cfg.Printer.MAC)
		}),
		ModelMatches: identityMatches(reply.Result.Model, reply.Result.PrinterModel, func(value string) bool {
			return value == cfg.ModelCode()
		}),
	}, nil
}

func redactImportResponse(data []byte) json.RawMessage {
	if !json.Valid(data) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var response any
	if decoder.Decode(&response) != nil {
		return nil
	}
	redactImportCredentials(response)
	redacted, _ := json.Marshal(response)
	return redacted
}

func redactImportCredentials(value any) {
	switch fields := value.(type) {
	case map[string]any:
		for name, field := range fields {
			key := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
			if strings.Contains(key, "token") || strings.Contains(key, "password") ||
				strings.Contains(key, "secret") || strings.Contains(key, "credential") ||
				strings.Contains(key, "authorization") || strings.HasSuffix(key, "key") {
				fields[name] = "[redacted]"
				continue
			}
			redactImportCredentials(field)
		}
	case []any:
		for _, item := range fields {
			redactImportCredentials(item)
		}
	}
}
