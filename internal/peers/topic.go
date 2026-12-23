package peers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const (
	topicFileName = "peers.topic"
	topicPrefix   = "devflow-"
	topicHexLen   = 16
	topicRandLen  = topicHexLen / 2
)

// topicRand is the random source for new topic names; tests replace it.
var topicRand io.Reader = rand.Reader

func topicPath(dataDir string) string {
	return filepath.Join(dataDir, topicFileName)
}

// parseTopic returns the topic name in data when it has the dedicated topic
// format: one line of "devflow-" plus 16 lowercase hexadecimal characters,
// optionally followed by one newline.
func parseTopic(data []byte) (string, bool) {
	if len(data) > 0 && data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	name := string(data)
	if len(name) != len(topicPrefix)+topicHexLen || !strings.HasPrefix(name, topicPrefix) {
		return "", false
	}
	for i := len(topicPrefix); i < len(name); i++ {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return name, true
}

func newTopicName() (string, error) {
	var b [topicRandLen]byte
	if _, err := io.ReadFull(topicRand, b[:]); err != nil {
		return "", err
	}
	return topicPrefix + hex.EncodeToString(b[:]), nil
}

// loadTopic reads the dedicated topic from dataDir, generating and writing
// one when the file is missing or malformed. It never returns an error: an
// unavailable topic yields an empty string and a warning naming the file path.
func loadTopic(dataDir string, logger *slog.Logger) string {
	if logger == nil {
		logger = slog.Default()
	}
	path := topicPath(dataDir)
	if dataDir == "" {
		logger.Warn("peers: data directory is empty; topic file is unavailable", "path", path)
		return ""
	}

	//nolint:gosec // G304: the topic path is derived from the configured data directory.
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if name, ok := parseTopic(data); ok {
			return name
		}
		name, genErr := newTopicName()
		if genErr != nil {
			logger.Warn("peers: cannot generate a replacement topic", "path", path, "error", genErr)
			return ""
		}
		if writeErr := writeTopicFile(path, name); writeErr != nil {
			logger.Warn("peers: cannot replace malformed topic file", "path", path, "error", writeErr)
			return ""
		}
		logger.Warn("peers: replaced malformed topic file", "path", path)
		return name
	case errors.Is(err, fs.ErrNotExist):
		name, genErr := newTopicName()
		if genErr != nil {
			logger.Warn("peers: cannot generate a topic name", "path", path, "error", genErr)
			return ""
		}
		if writeErr := writeTopicFile(path, name); writeErr != nil {
			logger.Warn("peers: cannot write topic file", "path", path, "error", writeErr)
			return ""
		}
		return name
	default:
		logger.Warn("peers: cannot read topic file", "path", path, "error", err)
		return ""
	}
}

// writeTopicFile writes name to path atomically: it writes a temporary file
// in the same directory, syncs it, and renames it over path. A failure removes
// the temporary file.
func writeTopicFile(path, name string) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, "."+topicFileName+"-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		if err != nil {
			_ = os.Remove(tempPath)
		}
	}()

	if err = temp.Chmod(0o600); err != nil {
		return err
	}
	if _, err = temp.WriteString(name + "\n"); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	closed = true
	if err = temp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tempPath, path); err != nil {
		return err
	}
	return nil
}
