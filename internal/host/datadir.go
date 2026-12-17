// Package host implements the devflow service.
package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type dataPaths struct {
	Dir      string
	Lock     string
	Database string
	Log      string
}

func pathsOf(dir string) dataPaths {
	return dataPaths{
		Dir:      dir,
		Lock:     filepath.Join(dir, "devflow.lock"),
		Database: filepath.Join(dir, "state.db"),
		Log:      filepath.Join(dir, "logs", "devflow.log"),
	}
}

func prepareFiles(p dataPaths) error {
	if err := prepareDir(p.Dir, "数据目录"); err != nil {
		return err
	}
	logsDir := filepath.Dir(p.Log)
	if err := prepareDir(logsDir, "日志目录"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Lock, "锁文件"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Database+"-wal", "数据库 WAL 文件"); err != nil {
		return err
	}
	if err := prepareExistingFile(p.Database+"-shm", "数据库共享内存文件"); err != nil {
		return err
	}
	if err := prepareDatabaseFile(p.Database); err != nil {
		return err
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return fmt.Errorf("读取日志目录 %s：%w", logsDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := prepareExistingFile(filepath.Join(logsDir, entry.Name()), "日志文件"); err != nil {
			return err
		}
	}
	return nil
}

func prepareDir(path, name string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("建立%s %s：%w", name, path, err)
	}
	//nolint:gosec // G302: the data and log directories must be 0700 so only the service can enter them.
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("设置%s %s 的权限：%w", name, path, err)
	}
	return nil
}

func prepareExistingFile(path, name string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取%s %s 的属性：%w", name, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s %s 是一个目录", name, path)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("设置%s %s 的权限：%w", name, path, err)
	}
	return nil
}

func prepareDatabaseFile(path string) error {
	//nolint:gosec // G304: the database path comes from the configured data directory.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if cerr := f.Chmod(0o600); cerr != nil {
			_ = f.Close()
			return fmt.Errorf("设置数据库文件 %s 的权限：%w", path, cerr)
		}
		if cerr := f.Close(); cerr != nil {
			return fmt.Errorf("建立数据库文件 %s：%w", path, cerr)
		}
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("建立数据库文件 %s：%w", path, err)
	}
	info, lerr := os.Lstat(path)
	if lerr != nil {
		return fmt.Errorf("读取数据库文件 %s 的属性：%w", path, lerr)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if _, serr := os.Stat(path); errors.Is(serr, os.ErrNotExist) {
			return fmt.Errorf("数据库文件 %s 是符号链接，但链接目标不存在", path)
		} else if serr != nil {
			return fmt.Errorf("读取数据库文件 %s 的链接目标属性：%w", path, serr)
		}
	}
	return prepareExistingFile(path, "数据库文件")
}
