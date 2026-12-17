package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

const (
	lockReadAttempts = 10
	lockReadDelay    = 10 * time.Millisecond
)

type lockInfo struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Address   string    `json:"address"`
}

type lockedError struct {
	Path      string
	PID       int
	StartedAt time.Time
	Address   string
}

func (e *lockedError) Error() string {
	if e.PID == 0 {
		return fmt.Sprintf("data directory is in use by another service (lock file %s), and the occupant's PID and start time cannot be read", e.Path)
	}
	started := "unknown"
	if !e.StartedAt.IsZero() {
		started = clock.Local(e.StartedAt).Format(time.RFC3339)
	}
	if e.Address != "" {
		return fmt.Sprintf("data directory is in use by another service (lock file %s): process %d, started at %s, listening on %s", e.Path, e.PID, started, e.Address)
	}
	return fmt.Sprintf("data directory is in use by another service (lock file %s): process %d, started at %s, listener not opened yet", e.Path, e.PID, started)
}

type dirLock struct {
	mu   sync.Mutex
	file *os.File
	path string
	info lockInfo
}

func acquireLock(p dataPaths, startedAt time.Time) (*dirLock, error) {
	if err := ensureDataDir(p.Dir); err != nil {
		return nil, err
	}
	f, err := openLockFile(p.Lock)
	if err != nil {
		return nil, err
	}
	locked, err := tryLockFile(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock file %s: %w", p.Lock, err)
	}
	if locked {
		info, ok := readOccupant(f)
		_ = f.Close()
		if !ok {
			return nil, &lockedError{Path: p.Lock}
		}
		return nil, &lockedError{
			Path:      p.Lock,
			PID:       info.PID,
			StartedAt: info.StartedAt,
			Address:   info.Address,
		}
	}
	info := lockInfo{
		PID:       os.Getpid(),
		StartedAt: startedAt.UTC(),
	}
	if err := writeLockInfo(f, info); err != nil {
		unlockErr := unlockFile(f)
		closeErr := f.Close()
		return nil, fmt.Errorf("write lock file %s: %w", p.Lock, errors.Join(err, unlockErr, closeErr))
	}
	return &dirLock{file: f, path: p.Lock, info: info}, nil
}

func (l *dirLock) SetAddress(addr string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return fmt.Errorf("lock file %s has already been released", l.path)
	}
	l.info.Address = addr
	if err := writeLockInfo(l.file, l.info); err != nil {
		return fmt.Errorf("write lock file %s: %w", l.path, err)
	}
	return nil
}

func (l *dirLock) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	unlockErr := unlockFile(f)
	closeErr := f.Close()
	switch {
	case unlockErr != nil && closeErr != nil:
		return fmt.Errorf("unlock and close lock file %s: %w", l.path, errors.Join(unlockErr, closeErr))
	case unlockErr != nil:
		return fmt.Errorf("unlock lock file %s: %w", l.path, unlockErr)
	case closeErr != nil:
		return fmt.Errorf("close lock file %s: %w", l.path, closeErr)
	default:
		return nil
	}
}

func unlockFile(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return err
	}
}

func ensureDataDir(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("data directory %s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read attributes of data directory %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create data directory %s: %w", dir, err)
	}
	//nolint:gosec // G302: the data directory must be 0700 so only the service can enter it.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("set permissions on data directory %s: %w", dir, err)
	}
	return nil
}

func openLockFile(path string) (*os.File, error) {
	//nolint:gosec // G304: the lock path comes from the configured data directory.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if cerr := f.Chmod(0o600); cerr != nil {
			_ = f.Close()
			return nil, fmt.Errorf("set permissions on lock file %s: %w", path, cerr)
		}
		return f, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("open lock file %s: %w", path, err)
	}
	//nolint:gosec // G304: the lock path comes from the configured data directory.
	f, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", path, err)
	}
	return f, nil
}

func tryLockFile(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return false, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EAGAIN):
			return true, nil
		default:
			return false, err
		}
	}
}

func readOccupant(f *os.File) (lockInfo, bool) {
	for attempt := 0; attempt < lockReadAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(lockReadDelay)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			continue
		}
		data, err := io.ReadAll(f)
		if err != nil {
			continue
		}
		var info lockInfo
		if err := json.Unmarshal(data, &info); err != nil {
			continue
		}
		if info.PID > 0 && !info.StartedAt.IsZero() && occupantProcessExists(info.PID) {
			return info, true
		}
	}
	return lockInfo{}, false
}

func occupantProcessExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	return processExistsError(syscall.Kill(pid, 0))
}

func processExistsError(err error) bool {
	return err == nil || errors.Is(err, syscall.EPERM)
}

func writeLockInfo(f *os.File, info lockInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	return f.Truncate(int64(len(data)))
}
