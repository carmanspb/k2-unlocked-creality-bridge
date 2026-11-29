package registration

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const credentialsFile = "cloud-credentials.json"

type credentials struct {
	Version      int    `json:"version"`
	Token        string `json:"tb_token"`
	MAC          string `json:"mac"`
	Model        string `json:"model"`
	Region       string `json:"region"`
	MACMatches   *bool  `json:"cloud_mac_matches,omitempty"`
	ModelMatches *bool  `json:"cloud_model_matches,omitempty"`
}

func openFile(path string, flags int, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, mode)
}

func lockDirectory(path string) (func(), error) {
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, errors.New("could not create registration state directory")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("registration state directory must be a private directory")
	}

	lock, err := openFile(filepath.Join(path, "registration.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("could not open registration lock")
	}
	lockInfo, err := lock.Stat()
	if err != nil || !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm()&0077 != 0 {
		lock.Close()
		return nil, errors.New("registration lock must be a private regular file")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("could not acquire registration lock; check for another bridge process")
	}
	return func() { lock.Close() }, nil
}

func loadCredentials(cfg Config) (string, error) {
	data, err := readRegularFile(filepath.Join(cfg.StateDir, credentialsFile), true)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("could not read private Cloud credentials")
	}
	var saved credentials
	if json.Unmarshal(data, &saved) != nil || saved.Version != 1 || !validText(saved.Token, 4096) {
		return "", errors.New("saved Cloud credentials are invalid")
	}
	if !strings.EqualFold(saved.MAC, cfg.Printer.MAC) || saved.Model != modelCode(cfg.Printer.Model) || saved.Region != cfg.Cloud.Region {
		return "", errors.New("saved Cloud credentials do not match the configured MAC, model, or region")
	}
	return saved.Token, nil
}

func saveCredentials(cfg Config, result modelRegistration) error {
	data, err := json.Marshal(credentials{
		Version:      1,
		Token:        result.Token,
		MACMatches:   result.MACMatches,
		ModelMatches: result.ModelMatches,
		MAC:          cfg.Printer.MAC,
		Model:        modelCode(cfg.Printer.Model),
		Region:       cfg.Cloud.Region,
	})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(cfg.StateDir, ".cloud-credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(append(data, '\n'))
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(file.Name(), filepath.Join(cfg.StateDir, credentialsFile)); err != nil {
		return err
	}
	dir, err := os.Open(cfg.StateDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// OpenSession loads matching credentials and reserves the account for one local process.
func OpenSession(cfg Config) (token string, release func(), err error) {
	unlock, err := lockDirectory(cfg.StateDir)
	if err != nil {
		return "", nil, err
	}
	token, err = loadCredentials(cfg)
	if err != nil || token == "" {
		unlock()
		if err == nil {
			err = errors.New("run registration before connecting to Creality Cloud")
		}
		return "", nil, err
	}
	return token, unlock, nil
}

// ModelCode returns the Cloud identifier for the configured printer model.
func (cfg Config) ModelCode() string {
	return modelCode(cfg.Printer.Model)
}
