package registration

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

var (
	errNoKey        = errors.New("place one .tk file beside the Bridge configuration")
	errMultipleKeys = errors.New("multiple TK files found; leave only one .tk file beside the Bridge configuration")
)

// Status contains no key material, file paths or device identifiers.
type Status struct {
	Registered bool   `json:"registered"`
	KeyStatus  string `json:"key_status"`
}

func RegistrationStatus(cfg Config) (Status, error) {
	token, err := loadCredentials(&cfg)
	if err != nil {
		return Status{KeyStatus: "unavailable"}, err
	}
	state := Status{Registered: token != "", KeyStatus: "available"}
	path, err := cfg.registrationKeyPath()
	switch {
	case errors.Is(err, errNoKey):
		state.KeyStatus = "missing"
	case errors.Is(err, errMultipleKeys):
		state.KeyStatus = "multiple"
	case err != nil:
		state.KeyStatus = "unavailable"
	case cfg.keyDirectory == "":
		info, e := os.Lstat(path)
		if errors.Is(e, os.ErrNotExist) {
			state.KeyStatus = "missing"
		} else if e != nil || !info.Mode().IsRegular() {
			state.KeyStatus = "unavailable"
		}
	}
	return state, nil
}

// DeleteRegistration is called only after the Cloud worker releases its session.
func DeleteRegistration(cfg Config) error {
	unlock, err := lockDirectory(cfg.StateDir)
	if err != nil {
		return err
	}
	defer unlock()
	for _, name := range []string{mediaTokenFile, credentialsFile} {
		if err := os.Remove(filepath.Join(cfg.StateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("could not remove local Cloud credentials")
		}
	}
	return nil
}

// Modes is private service state. Editing the shared CFG cannot turn on Cloud.
type Modes struct {
	Print bool `json:"print_enabled"`
	Cloud bool `json:"cloud_enabled"`
}

const modesFile = "bridge-modes.json"

func LoadModes(cfg Config) (Modes, error) {
	if err := ensurePrivateDirectory(cfg.StateDir); err != nil {
		return Modes{}, err
	}
	data, err := readRegularFile(filepath.Join(cfg.StateDir, modesFile), true)
	if errors.Is(err, os.ErrNotExist) {
		return Modes{Print: cfg.LAN.Bind != ""}, nil
	}
	var m Modes
	if err != nil || json.Unmarshal(data, &m) != nil {
		return Modes{}, errors.New("could not read Bridge modes")
	}
	return m, nil
}

func SaveModes(cfg Config, m Modes) error {
	if err := ensurePrivateDirectory(cfg.StateDir); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writePrivateState(cfg.StateDir, modesFile, data)
}

// Never remove a replacement key uploaded while the import was in flight.
func removeImportedKey(path string, original os.FileInfo, data []byte) bool {
	if original == nil || !original.Mode().IsRegular() {
		return false
	}
	current, err := readRegularFile(path, false)
	if err != nil || !bytes.Equal(data, current) {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && os.SameFile(original, info) && os.Remove(path) == nil
}
