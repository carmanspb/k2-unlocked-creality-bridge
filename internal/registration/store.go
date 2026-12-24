package registration

import (
	"crypto/sha256"
	"encoding/hex"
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

func ensurePrivateDirectory(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return errors.New("could not create registration state directory")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("registration state directory must be a private directory")
	}

	return nil
}

func lockDirectory(path string) (func(), error) {
	if err := ensurePrivateDirectory(path); err != nil {
		return nil, err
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

func loadCredentials(cfg *Config) (string, error) {
	data, err := readRegularFile(filepath.Join(cfg.StateDir, credentialsFile), true)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("could not read private Cloud credentials")
	}
	var saved credentials
	if json.Unmarshal(data, &saved) != nil || saved.Version != 1 || !validText(saved.Token, 4096) ||
		!macPattern.MatchString(saved.MAC) || saved.MAC == "000000000000" {
		return "", errors.New("saved Cloud credentials are invalid")
	}
	if (!cfg.automaticMAC && !strings.EqualFold(saved.MAC, cfg.Printer.MAC)) || saved.Model != modelCode(cfg.Printer.Model) || saved.Region != cfg.Cloud.Region {
		return "", errors.New("saved Cloud credentials do not match the configured MAC, model, or region")
	}
	// Keep the registered Cloud serial stable when network hardware changes.
	cfg.Printer.MAC = saved.MAC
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
	return writePrivateState(cfg.StateDir, credentialsFile, data)
}

// MediaTokenStore keeps the app's media token bound to a saved registration.
type MediaTokenStore struct {
	dir, owner string
}

type mediaTokenState struct {
	Owner string `json:"owner"`
	Token string `json:"token"`
}

const mediaTokenFile = "cloud-media-token.json"

func NewMediaTokenStore(cfg Config, registrationToken string) MediaTokenStore {
	owner := sha256.Sum256([]byte("creality-media-token\x00" + cfg.Cloud.Region + "\x00" + registrationToken))
	return MediaTokenStore{cfg.StateDir, hex.EncodeToString(owner[:])}
}

func (store MediaTokenStore) Load() string {
	data, err := readRegularFile(filepath.Join(store.dir, mediaTokenFile), true)
	var state mediaTokenState
	if err != nil || json.Unmarshal(data, &state) != nil || state.Owner != store.owner || !validText(state.Token, 8192) {
		return ""
	}
	return state.Token
}

func (store MediaTokenStore) Save(token string) error {
	if !validText(token, 8192) {
		return errors.New("invalid Cloud media token")
	}
	data, err := json.Marshal(mediaTokenState{store.owner, token})
	if err != nil {
		return err
	}
	return writePrivateState(store.dir, mediaTokenFile, data)
}

func writePrivateState(dir, name string, data []byte) error {
	file, err := os.CreateTemp(dir, "."+name+"-*")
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
	if err := os.Rename(file.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// OpenSession loads matching credentials and reserves the account for one local process.
func OpenSession(cfg *Config) (token string, release func(), err error) {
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
