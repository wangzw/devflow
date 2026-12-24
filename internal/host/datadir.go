// Package host implements the devflow service.
package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type dataPaths struct {
	Dir         string
	Lock        string
	Database    string
	Log         string
	Fingerprint string
	Backups     string
	// PeersTopic is the dedicated topic file managed by the peers module.
	// It is an allowed data directory file, but the host never checks,
	// creates, backs up, migrates or fingerprints it.
	PeersTopic string
}

func pathsOf(dir string) dataPaths {
	return dataPaths{
		Dir:         dir,
		Lock:        filepath.Join(dir, "devflow.lock"),
		Database:    filepath.Join(dir, "state.db"),
		Log:         filepath.Join(dir, "logs", "devflow.log"),
		Fingerprint: filepath.Join(dir, "schema.fingerprint"),
		Backups:     filepath.Join(dir, "backups"),
		PeersTopic:  filepath.Join(dir, "peers.topic"),
	}
}

func prepareFiles(p dataPaths) error {
	if err := prepareDir(p.Dir, "data directory"); err != nil {
		return err
	}
	// peers.topic is deliberately not prepared here: the peers module owns it
	// and the host must leave it untouched whether peers is enabled or not.
	logsDir := filepath.Dir(p.Log)
	if err := prepareDir(logsDir, "log directory"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Lock, "lock file"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Database+"-wal", "database WAL file"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Database+"-shm", "database shared-memory file"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Fingerprint, "schema fingerprint file"); err != nil {
		return err
	}
	if err := prepareExistingBackups(p.Backups); err != nil {
		return err
	}
	if err := prepareDatabaseFile(p.Database); err != nil {
		return err
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return fmt.Errorf("read log directory %s: %w", logsDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := prepareExistingFile(filepath.Join(logsDir, entry.Name()), "log file"); err != nil {
			return err
		}
	}
	return nil
}

func prepareExistingBackups(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read attributes of backup directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("backup directory %s is not a directory", path)
	}
	if info.Mode().Perm() != 0o700 {
		if prepErr := prepareDir(path, "backup directory"); prepErr != nil {
			return prepErr
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read backup directory %s: %w", path, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if fileErr := prepareExistingFile(filepath.Join(path, entry.Name()), "backup file"); fileErr != nil {
			return fileErr
		}
	}
	return nil
}

func prepareDir(path, name string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create %s %s: %w", name, path, err)
	}
	//nolint:gosec // G302: the data and log directories must be 0700 so only the service can enter them.
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("set permissions on %s %s: %w", name, path, err)
	}
	return nil
}

func prepareExistingFile(path, name string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read attributes of %s %s: %w", name, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s %s is a directory", name, path)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("set permissions on %s %s: %w", name, path, err)
	}
	return nil
}

func prepareDatabaseFile(path string) error {
	//nolint:gosec // G304: the database path comes from the configured data directory.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if cerr := f.Chmod(0o600); cerr != nil {
			_ = f.Close()
			return fmt.Errorf("set permissions on database file %s: %w", path, cerr)
		}
		if cerr := f.Close(); cerr != nil {
			return fmt.Errorf("create database file %s: %w", path, cerr)
		}
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create database file %s: %w", path, err)
	}
	info, lerr := os.Lstat(path)
	if lerr != nil {
		return fmt.Errorf("read attributes of database file %s: %w", path, lerr)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if _, serr := os.Stat(path); errors.Is(serr, os.ErrNotExist) {
			return fmt.Errorf("database file %s is a symbolic link whose target does not exist", path)
		} else if serr != nil {
			return fmt.Errorf("read attributes of database file %s link target: %w", path, serr)
		}
	}
	return prepareExistingFile(path, "database file")
}
