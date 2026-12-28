package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/carmanspb/k2-unlocked-creality-bridge/internal/registration"
)

const maxStagingBytes int64 = 768 * 1024 * 1024
const stagingFreeBytes uint64 = 16 * 1024 * 1024

var errStagingBusy = errors.New("temporary transfer storage is busy or full")

// The process owns this pool, including while both managed modes are off.
// Never remove the lock file: another process must lock the same inode.
type transferStorage struct {
	mu        sync.Mutex
	roots     map[string]*os.Root
	owned     []*os.Root
	locks     []*os.File
	reserved  int64
	limit     int64
	available func(*os.Root) (uint64, error)
	ready     bool
}

func openTransferStorage(cfg registration.Config) (*transferStorage, error) {
	s := &transferStorage{roots: make(map[string]*os.Root), limit: maxStagingBytes, available: stagingAvailable}
	for _, directory := range []string{cfg.TemporaryDir, cfg.LAN.UploadDir} {
		directory = filepath.Clean(directory)
		if directory == "." {
			s.close()
			return nil, errors.New("temporary directory is required")
		}
		if s.roots[directory] != nil {
			continue
		}
		if err := s.lockDirectory(directory); err != nil {
			s.close()
			return nil, err
		}
	}
	s.ready = true
	// All locks are acquired before cleanup, so a second process cannot touch
	// any staging file owned by the running process.
	for _, root := range s.owned {
		if err := cleanStaging(root); err != nil {
			s.close()
			return nil, err
		}
	}
	return s, nil
}

func (s *transferStorage) lockDirectory(directory string) error {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	existing, err := s.retainedRoot(root)
	if err != nil {
		root.Close()
		return err
	}
	if existing != nil {
		s.roots[directory] = existing
		root.Close()
		return nil
	}
	file, err := root.OpenFile(".bridge-transfer.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		root.Close()
		return err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		root.Close()
		return errors.New("Bridge temporary storage is already in use")
	}
	s.roots[directory] = root
	s.owned = append(s.owned, root)
	s.locks = append(s.locks, file)
	return nil
}

func (s *transferStorage) retainedRoot(root *os.Root) (*os.Root, error) {
	info, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	for _, existing := range s.owned {
		previous, err := existing.Stat(".")
		if err != nil {
			return nil, err
		}
		if os.SameFile(info, previous) {
			return existing, nil
		}
	}
	return nil, nil
}

func cleanStaging(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !stagingName(entry.Name()) {
			continue
		}
		// Remove only Bridge's flat staging namespace, never user files or
		// directory trees. Symlink removal unlinks the entry, not its target.
		if entry.IsDir() {
			return fmt.Errorf("unexpected staging directory %q", entry.Name())
		}
		if err := root.Remove(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

func stagingName(name string) bool {
	for _, prefix := range []string{"creality-lan-gcode-", "k2-cloud-payload-", "k2-cloud-gcode-", "k2-timelapse-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// capacityLocked uses the same conservative accounting for preflight and
// admission. A snapshot does not promise space to a future transfer.
func (s *transferStorage) capacityLocked(directory string) (int64, error) {
	root := s.roots[filepath.Clean(directory)]
	if root == nil {
		return 0, errStagingBusy
	}
	free, err := s.available(root)
	if err != nil {
		return 0, err
	}
	keep := uint64(s.reserved) + stagingFreeBytes
	if free <= keep {
		return 0, nil
	}
	return int64(min(free-keep, uint64(s.limit-s.reserved))), nil
}

func (s *transferStorage) usableMiB(directory string, fileLimit int64) (int64, error) {
	if s == nil {
		return 0, errStagingBusy
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	capacity, err := s.capacityLocked(directory)
	return min(capacity, fileLimit) / (1024 * 1024), err
}

func (s *transferStorage) reserve(directory string, amount int64) (func(), error) {
	if s == nil {
		return nil, errors.New("Bridge temporary storage is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if amount <= 0 || amount > s.limit-s.reserved {
		return nil, errStagingBusy
	}
	available, err := s.capacityLocked(directory)
	if err != nil {
		return nil, err
	}
	if available < amount {
		return nil, errStagingBusy
	}
	s.reserved += amount
	var once sync.Once
	return func() { once.Do(func() { s.mu.Lock(); s.reserved -= amount; s.mu.Unlock() }) }, nil
}

func (s *transferStorage) create(directory, prefix string) (*os.File, error) {
	if s == nil || s.roots[filepath.Clean(directory)] == nil {
		return nil, errors.New("Bridge temporary storage is unavailable")
	}
	root := s.roots[filepath.Clean(directory)]
	for range 10 {
		file, err := root.OpenFile(prefix+rand.Text(), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if !errors.Is(err, os.ErrExist) {
			return file, err
		}
	}
	return nil, errors.New("could not allocate unique staging file")
}

func (s *transferStorage) remove(directory string, file *os.File) {
	_ = s.roots[filepath.Clean(directory)].Remove(filepath.Base(file.Name()))
}

func stagingAvailable(root *os.Root) (uint64, error) {
	directory, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer directory.Close()
	var stat syscall.Statfs_t
	if err := syscall.Fstatfs(int(directory.Fd()), &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func (s *transferStorage) close() {
	if s.ready {
		for _, root := range s.owned {
			_ = cleanStaging(root)
		}
	}
	for _, root := range s.owned {
		root.Close()
	}
	for _, lock := range s.locks {
		lock.Close()
	}
}
