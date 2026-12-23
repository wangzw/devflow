package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
)

type migrationFingerprintEntry struct {
	module  string
	dialect string
	name    string
	content []byte
}

type migrationFingerprintSet struct {
	module     string
	migrations db.Migrations
}

func computeFingerprint(reg *core.Registry) (string, error) {
	resources := core.Resources[db.Migrations](reg)
	sets := make([]migrationFingerprintSet, 0, len(resources))
	for _, resource := range resources {
		sets = append(sets, migrationFingerprintSet{module: resource.Module, migrations: resource.Value})
	}
	return computeFingerprintSets(sets)
}

// computeFingerprintModules computes the schema fingerprint of the migration
// resources declared by modules without constructing a speed registry. Startup
// uses it before the runtime registry exists; migrate can use either form.
func computeFingerprintModules(modules []core.Module) (string, error) {
	var sets []migrationFingerprintSet
	for _, module := range modules {
		for _, resource := range module.Resources {
			if migrations, ok := resource.(db.Migrations); ok {
				sets = append(sets, migrationFingerprintSet{module: module.Name, migrations: migrations})
			}
		}
	}
	return computeFingerprintSets(sets)
}

func computeFingerprintSets(sets []migrationFingerprintSet) (string, error) {
	var entries []migrationFingerprintEntry
	for _, set := range sets {
		if set.migrations.FS == nil {
			continue
		}
		dialects, err := fs.ReadDir(set.migrations.FS, ".")
		if err != nil {
			return "", fmt.Errorf("listing migration dialects of module %q: %w", set.module, err)
		}
		for _, dialectEntry := range dialects {
			if !dialectEntry.IsDir() {
				continue
			}
			dialect := dialectEntry.Name()
			files, err := fs.ReadDir(set.migrations.FS, dialect)
			if err != nil {
				return "", fmt.Errorf("listing %q migrations of module %q: %w", dialect, set.module, err)
			}
			for _, fileEntry := range files {
				if fileEntry.IsDir() {
					continue
				}
				content, err := fs.ReadFile(set.migrations.FS, path.Join(dialect, fileEntry.Name()))
				if err != nil {
					return "", fmt.Errorf("reading migration %q of module %q: %w", fileEntry.Name(), set.module, err)
				}
				entries = append(entries, migrationFingerprintEntry{
					module:  set.module,
					dialect: dialect,
					name:    fileEntry.Name(),
					content: content,
				})
			}
		}
	}
	slices.SortFunc(entries, func(a, b migrationFingerprintEntry) int {
		if c := strings.Compare(a.module, b.module); c != 0 {
			return c
		}
		if c := strings.Compare(a.dialect, b.dialect); c != 0 {
			return c
		}
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return bytes.Compare(a.content, b.content)
	})

	digest := sha256.New()
	for _, entry := range entries {
		digest.Write([]byte(entry.module))
		digest.Write([]byte{0})
		digest.Write([]byte(entry.dialect))
		digest.Write([]byte{0})
		digest.Write([]byte(entry.name))
		digest.Write([]byte{0})
		digest.Write([]byte(strconv.Itoa(len(entry.content))))
		digest.Write([]byte{0})
		digest.Write(entry.content)
		digest.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(digest.Sum(nil)), nil
}

func readFingerprint(path string) (string, bool, error) {
	//nolint:gosec // G304: the fingerprint path is derived from the configured data directory.
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimSpace(string(data)), true, nil
}

func writeFingerprint(path, fingerprint string) error {
	content := strings.TrimRight(fingerprint, "\r\n") + "\n"
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}
	if err := temp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := temp.WriteString(content); err != nil {
		cleanup()
		return err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	if err := renameFingerprint(tempPath, path); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return nil
}

var renameFingerprint = os.Rename
