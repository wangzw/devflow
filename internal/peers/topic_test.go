package peers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	deterministicTopic = "devflow-0001020304050607"
	secondTopic        = "devflow-ffffffffffffffff"
)

func deterministicBytes() []byte {
	return []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}
}

type recordedLog struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

type captureHandler struct {
	mu      sync.Mutex
	records []recordedLog
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, rec slog.Record) error {
	attrs := make(map[string]string, rec.NumAttrs())
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, recordedLog{level: rec.Level, msg: rec.Message, attrs: attrs})
	h.mu.Unlock()
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureHandler) snapshot() []recordedLog {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]recordedLog, len(h.records))
	copy(out, h.records)
	return out
}

func newCaptureLogger() (*slog.Logger, *captureHandler) {
	h := &captureHandler{}
	return slog.New(h), h
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("random source failed")
}

func useTopicRand(t *testing.T, data []byte) {
	t.Helper()
	original := topicRand
	topicRand = bytes.NewReader(data)
	t.Cleanup(func() { topicRand = original })
}

func assertNoTopicTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "."+topicFileName+"-") {
			t.Errorf("temporary topic file left behind: %s", entry.Name())
		}
	}
}

func assertSingleWarning(t *testing.T, logs []recordedLog, wantPath string) {
	t.Helper()
	if len(logs) != 1 {
		t.Fatalf("log records = %d (%+v), want 1 warning", len(logs), logs)
	}
	if logs[0].level != slog.LevelWarn {
		t.Errorf("log level = %v, want WARN", logs[0].level)
	}
	if logs[0].msg == "" {
		t.Error("warning message is empty")
	}
	if got := logs[0].attrs["path"]; got != wantPath {
		t.Errorf("warning path = %q, want %q", got, wantPath)
	}
}

func TestTopicValidFileIsReused(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"one line", "devflow-3f9a0c7be21d4458", "devflow-3f9a0c7be21d4458"},
		{"one trailing newline", "devflow-3f9a0c7be21d4458\n", "devflow-3f9a0c7be21d4458"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := topicPath(dir)
			if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			original := topicRand
			topicRand = failingReader{}
			t.Cleanup(func() { topicRand = original })

			logger, handler := newCaptureLogger()
			if got := loadTopic(dir, logger); got != tc.want {
				t.Fatalf("loadTopic() = %q, want %q", got, tc.want)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.content {
				t.Errorf("valid topic file content = %q, want unchanged %q", data, tc.content)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o644 {
				t.Errorf("valid topic file mode = %o, want unchanged 0644", info.Mode().Perm())
			}
			if logs := handler.snapshot(); len(logs) != 0 {
				t.Errorf("valid topic logged %d records, want none: %+v", len(logs), logs)
			}
			assertNoTopicTempFiles(t, dir)
		})
	}
}

func TestTopicMalformedContentIsReplaced(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"empty file", ""},
		{"only newline", "\n"},
		{"wrong prefix", "other-0123456789abcdef"},
		{"missing dash", "devflow0123456789abcdef"},
		{"uppercase hex", "devflow-0123456789ABCDEF"},
		{"short name", "devflow-0123456789abcde"},
		{"long name", "devflow-0123456789abcdef0"},
		{"non hex character", "devflow-0123456789abcdeg"},
		{"multiple lines", "devflow-0123456789abcdef\ndevflow-0123456789abcdef"},
		{"extra trailing newline", "devflow-0123456789abcdef\n\n"},
		{"leading space", " devflow-0123456789abcdef"},
		{"trailing space", "devflow-0123456789abcdef "},
		{"trailing tab", "devflow-0123456789abcdef\t"},
		{"crlf newline", "devflow-0123456789abcdef\r\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := topicPath(dir)
			if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			useTopicRand(t, deterministicBytes())

			logger, handler := newCaptureLogger()
			if got := loadTopic(dir, logger); got != deterministicTopic {
				t.Fatalf("loadTopic() = %q, want %q", got, deterministicTopic)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != deterministicTopic+"\n" {
				t.Errorf("replaced topic file content = %q, want %q", data, deterministicTopic+"\n")
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("replaced topic file mode = %o, want 0600", info.Mode().Perm())
			}
			assertSingleWarning(t, handler.snapshot(), path)
			assertNoTopicTempFiles(t, dir)
		})
	}
}

func TestTopicMissingFileGenerates(t *testing.T) {
	dir := t.TempDir()
	path := topicPath(dir)
	useTopicRand(t, deterministicBytes())

	logger, handler := newCaptureLogger()
	if got := loadTopic(dir, logger); got != deterministicTopic {
		t.Fatalf("loadTopic() = %q, want %q", got, deterministicTopic)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != deterministicTopic+"\n" {
		t.Errorf("generated topic file content = %q, want %q", data, deterministicTopic+"\n")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("generated topic file mode = %o, want 0600", info.Mode().Perm())
	}
	if logs := handler.snapshot(); len(logs) != 0 {
		t.Errorf("missing topic file logged %d records, want none: %+v", len(logs), logs)
	}
	assertNoTopicTempFiles(t, dir)

	topicRand = failingReader{}
	if got := loadTopic(dir, logger); got != deterministicTopic {
		t.Fatalf("second loadTopic() = %q, want existing %q", got, deterministicTopic)
	}
	if logs := handler.snapshot(); len(logs) != 0 {
		t.Errorf("existing valid topic logged %d records, want none: %+v", len(logs), logs)
	}
}

func TestTopicWriteFailureRemovesTempFile(t *testing.T) {
	dir := t.TempDir()
	path := topicPath(dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := writeTopicFile(path, deterministicTopic); err == nil {
		t.Fatal("writeTopicFile() succeeded over a directory, want error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != topicFileName {
		t.Errorf("directory entries after failed write = %v, want only %s", entries, topicFileName)
	}
	assertNoTopicTempFiles(t, dir)
}

func TestTopicConcurrentReadsSeeCompleteContent(t *testing.T) {
	dir := t.TempDir()
	path := topicPath(dir)
	if err := writeTopicFile(path, deterministicTopic); err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				name := deterministicTopic
				if (i+offset)%2 == 1 {
					name = secondTopic
				}
				if err := writeTopicFile(path, name); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				data, err := os.ReadFile(path)
				if err != nil {
					errs <- err
					return
				}
				content := string(data)
				if content != deterministicTopic+"\n" && content != secondTopic+"\n" {
					errs <- fmt.Errorf("read partial or invalid topic content %q", content)
					return
				}
				got := loadTopic(dir, discard)
				if got != deterministicTopic && got != secondTopic {
					errs <- fmt.Errorf("loadTopic() = %q, want %q or %q", got, deterministicTopic, secondTopic)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	assertNoTopicTempFiles(t, dir)
}

func TestTopicReadFailure(t *testing.T) {
	dir := t.TempDir()
	path := topicPath(dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	logger, handler := newCaptureLogger()
	if got := loadTopic(dir, logger); got != "" {
		t.Fatalf("loadTopic() = %q, want empty topic", got)
	}
	assertSingleWarning(t, handler.snapshot(), path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Errorf("read failure path is no longer a directory")
	}
	assertNoTopicTempFiles(t, dir)
}

func TestTopicWriteFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	path := topicPath(dir)
	useTopicRand(t, deterministicBytes())

	logger, handler := newCaptureLogger()
	if got := loadTopic(dir, logger); got != "" {
		t.Fatalf("loadTopic() = %q, want empty topic", got)
	}
	assertSingleWarning(t, handler.snapshot(), path)
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("data directory stat error = %v, want not exist", err)
	}
}

func TestTopicEmptyDataDir(t *testing.T) {
	logger, handler := newCaptureLogger()
	if got := loadTopic("", logger); got != "" {
		t.Fatalf("loadTopic() = %q, want empty topic", got)
	}
	assertSingleWarning(t, handler.snapshot(), topicPath(""))
	if !strings.Contains(topicPath(""), topicFileName) {
		t.Errorf("empty data dir warning path = %q, want it to name %s", topicPath(""), topicFileName)
	}
}

func TestTopicRandomFailure(t *testing.T) {
	dir := t.TempDir()
	path := topicPath(dir)
	original := topicRand
	topicRand = failingReader{}
	t.Cleanup(func() { topicRand = original })

	logger, handler := newCaptureLogger()
	if got := loadTopic(dir, logger); got != "" {
		t.Fatalf("loadTopic() = %q, want empty topic", got)
	}
	assertSingleWarning(t, handler.snapshot(), path)
	assertNoTopicTempFiles(t, dir)
}
