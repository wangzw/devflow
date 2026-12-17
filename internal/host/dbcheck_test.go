package host

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	gosqlite "github.com/glebarez/go-sqlite"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
)

// TestDBCheckHealthyClosedDatabase checks that a cleanly closed database passes the check and keeps its bytes.
func TestDBCheckHealthyClosedDatabase(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, true, []migrationID{{Module: "ledger", File: "0001_init.sql"}}, 20)
	before := dbCheckTestRead(t, path)
	known := []migrationID{
		{Module: "ledger", File: "0001_init.sql"},
		{Module: "notify", File: "0001_notices.sql"},
	}
	if err := checkDatabase(context.Background(), path, known); err != nil {
		t.Fatalf("checkDatabase: %v", err)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("检查之后数据库文件的字节变了")
	}
	if wal, exists := dbCheckTestReadIfExists(t, path+"-wal"); exists && len(wal) != 0 {
		t.Errorf("检查之后 WAL 不是空的：%d 字节", len(wal))
	}
}

// TestDBCheckHealthyCrashWAL checks that a database copied with its uncheckpointed WAL and without the shared-memory file passes, keeps both files' bytes, and still exposes the WAL contents.
func TestDBCheckHealthyCrashWAL(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "state.db")
	handle, pool := dbCheckTestOpenUncheckpointed(t, src)
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("建立 notes 表：%v", err)
	}
	dbCheckTestInsertRecords(t, handle, []migrationID{{Module: "ledger", File: "0001_init.sql"}})
	for i := range 10 {
		if err := handle.Exec("INSERT INTO notes (body) VALUES (?)", fmt.Sprintf("wal note %d", i)).Error; err != nil {
			t.Fatalf("写入 notes：%v", err)
		}
	}
	if info, err := os.Stat(src + "-wal"); err != nil {
		t.Fatalf("源库没有留下 WAL：%v", err)
	} else if info.Size() == 0 {
		t.Fatalf("源库的 WAL 是空的")
	}

	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, pool)

	dbBefore := dbCheckTestRead(t, dst)
	walBefore := dbCheckTestRead(t, dst+"-wal")
	if err := checkDatabase(context.Background(), dst, []migrationID{{Module: "ledger", File: "0001_init.sql"}}); err != nil {
		t.Fatalf("checkDatabase: %v", err)
	}
	if after := dbCheckTestRead(t, dst); !bytes.Equal(dbBefore, after) {
		t.Errorf("崩溃 WAL 场景：检查之后数据库文件的字节变了")
	}
	if after := dbCheckTestRead(t, dst+"-wal"); !bytes.Equal(walBefore, after) {
		t.Errorf("崩溃 WAL 场景：检查之后 WAL 的字节变了")
	}

	readHandle, readPool := dbCheckTestOpenDSN(t, readOnlyDatabaseDSN(dst))
	defer dbCheckTestClose(t, readPool)
	var body string
	if err := readHandle.Raw("SELECT body FROM notes WHERE id = 1").Scan(&body).Error; err != nil {
		t.Fatalf("读取 WAL 里的内容：%v", err)
	}
	if body != "wal note 0" {
		t.Errorf("WAL 里的内容 = %q，想要 %q", body, "wal note 0")
	}
}

// TestDBCheckNewDatabase checks that a missing or empty database file passes without being created or written.
func TestDBCheckNewDatabase(t *testing.T) {
	t.Parallel()

	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("对不存在的数据库检查之后 stat 得到 %v，想要仍然不存在", err)
		}
	})

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("建立空数据库文件：%v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase: %v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("空数据库文件被写入了 %d 字节", len(got))
		}
	})

	t.Run("empty with empty WAL", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("建立空数据库文件：%v", err)
		}
		if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
			t.Fatalf("建立空 WAL 文件：%v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("checkDatabase: %v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("空数据库文件被写入了 %d 字节", len(got))
		}
		if got := dbCheckTestRead(t, path+"-wal"); len(got) != 0 {
			t.Errorf("空 WAL 被写入了 %d 字节", len(got))
		}
	})

	t.Run("empty with non-empty journal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("建立空数据库文件：%v", err)
		}
		journal := bytes.Repeat([]byte("j"), 512)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatalf("建立回滚日志：%v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("空数据库旁边有回滚日志时 checkDatabase 失败了：%v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("空数据库文件被写入了 %d 字节", len(got))
		}
		if got := dbCheckTestRead(t, path+"-journal"); !bytes.Equal(journal, got) {
			t.Errorf("检查之后回滚日志的字节变了")
		}
	})

	t.Run("empty with empty WAL and non-empty journal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("建立空数据库文件：%v", err)
		}
		if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
			t.Fatalf("建立空 WAL 文件：%v", err)
		}
		journal := bytes.Repeat([]byte("j"), 512)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatalf("建立回滚日志：%v", err)
		}
		if err := checkDatabase(context.Background(), path, nil); err != nil {
			t.Fatalf("空数据库和空 WAL 旁边有回滚日志时 checkDatabase 失败了：%v", err)
		}
		if got := dbCheckTestRead(t, path); len(got) != 0 {
			t.Errorf("空数据库文件被写入了 %d 字节", len(got))
		}
		if got := dbCheckTestRead(t, path+"-wal"); len(got) != 0 {
			t.Errorf("空 WAL 被写入了 %d 字节", len(got))
		}
		if got := dbCheckTestRead(t, path+"-journal"); !bytes.Equal(journal, got) {
			t.Errorf("检查之后回滚日志的字节变了")
		}
	})

	t.Run("non-empty beside non-empty journal", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		dbCheckTestCreateDB(t, path, false, nil, 5)
		dbBefore := dbCheckTestRead(t, path)
		journal := bytes.Repeat([]byte("j"), 512)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatalf("建立回滚日志：%v", err)
		}
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("非空数据库旁边有回滚日志时 checkDatabase 成功了")
		}
		var corrupt *corruptError
		if errors.As(err, &corrupt) {
			t.Fatalf("回滚日志被报成了损坏：%v", err)
		}
		for _, want := range []string{path, path + "-journal", "中断", "移走"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("错误说明 %q 里没有 %q", err.Error(), want)
			}
		}
		if after := dbCheckTestRead(t, path); !bytes.Equal(dbBefore, after) {
			t.Errorf("检查之后数据库文件字节变了")
		}
		if after := dbCheckTestRead(t, path+"-journal"); !bytes.Equal(journal, after) {
			t.Errorf("检查之后回滚日志字节变了")
		}
	})

	t.Run("one byte", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, []byte{'x'}, 0o600); err != nil {
			t.Fatalf("建立一字节的数据库文件：%v", err)
		}
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("1 字节的数据库文件被当成了新建数据库")
		}
		var corrupt *corruptError
		if !errors.As(err, &corrupt) {
			t.Fatalf("1 字节的数据库文件返回 %T：%v，想要 corruptError", err, err)
		}
		if after := dbCheckTestRead(t, path); !bytes.Equal([]byte{'x'}, after) {
			t.Errorf("1 字节的数据库文件被改动了")
		}
	})

	t.Run("empty beside non-empty WAL", func(t *testing.T) {
		t.Parallel()
		path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
			if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
				t.Fatalf("建立 notes 表：%v", err)
			}
			if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
				t.Fatalf("写入 notes：%v", err)
			}
		})
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("把数据库文件截成 0 字节：%v", err)
		}
		walBefore := dbCheckTestRead(t, path+"-wal")
		if len(walBefore) == 0 {
			t.Fatalf("WAL 是空的，无法测试有内容的 WAL")
		}
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("0 字节的数据库旁边有非空 WAL 时 checkDatabase 成功了")
		}
		var corrupt *corruptError
		if !errors.As(err, &corrupt) {
			t.Fatalf("0 字节数据库加非空 WAL 返回 %T：%v，想要 corruptError", err, err)
		}
		if corrupt.Path != path {
			t.Errorf("corruptError.Path = %q，想要 %q", corrupt.Path, path)
		}
		if after := dbCheckTestRead(t, path); len(after) != 0 {
			t.Errorf("数据库文件被写入了 %d 字节", len(after))
		}
		if after := dbCheckTestRead(t, path+"-wal"); !bytes.Equal(walBefore, after) {
			t.Errorf("检查之后 WAL 的字节变了")
		}
	})
}

// TestDBCheckCorruptHeader checks that a database whose header is replaced with text is reported as corrupt and left unchanged.
func TestDBCheckCorruptHeader(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	data := dbCheckTestRead(t, path)
	text := bytes.Repeat([]byte("not sqlite "), len(data)/len("not sqlite ")+1)
	copy(data, text)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("覆盖数据库文件头：%v", err)
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("覆盖文件头之后 checkDatabase 成功了")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("覆盖文件头返回 %T：%v，想要 corruptError", err, err)
	}
	if corrupt.Path != path {
		t.Errorf("corruptError.Path = %q，想要 %q", corrupt.Path, path)
	}
	if corrupt.Reason == "" {
		t.Errorf("corruptError.Reason 为空")
	}
	for _, want := range []string{path, corrupt.Reason, "没有改动", "state.db", "state.db-wal", "state.db-shm", "空的账"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误说明 %q 里没有 %q", err.Error(), want)
		}
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(data, after) {
		t.Errorf("损坏的数据库文件被改动了")
	}
	if wal, exists := dbCheckTestReadIfExists(t, path+"-wal"); exists && len(wal) != 0 {
		t.Errorf("检查之后多出的 WAL 不是空的：%d 字节", len(wal))
	}
}

// TestDBCheckTruncatedFile checks that a truncated multi-page database is reported as corrupt and left unchanged.
func TestDBCheckTruncatedFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateLargeDB(t, path, 120)
	data := dbCheckTestRead(t, path)
	if len(data) <= 2*4096 {
		t.Fatalf("数据库只有 %d 字节，不足以截短成多页损坏", len(data))
	}
	truncated := data[:len(data)/2]
	if err := os.WriteFile(path, truncated, 0o600); err != nil {
		t.Fatalf("截短数据库：%v", err)
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("截短之后 checkDatabase 成功了")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("截短文件返回 %T：%v，想要 corruptError", err, err)
	}
	lower := strings.ToLower(corrupt.Reason)
	if strings.Contains(lower, "not a database") {
		t.Errorf("截短的库被报成不是数据库：%q", corrupt.Reason)
	}
	if !strings.Contains(lower, "malformed") && !strings.Contains(corrupt.Reason, "11") {
		t.Errorf("截短库的原因 %q 看不出错误码 11", corrupt.Reason)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(truncated, after) {
		t.Errorf("截短的数据库文件被改动了")
	}
}

// TestDBCheckCorruptMiddlePage checks that overwriting a middle page is reported as corrupt with the first integrity-check reason and leaves the file unchanged.
func TestDBCheckCorruptMiddlePage(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateLargeDB(t, path, 200)
	data := dbCheckTestRead(t, path)
	if len(data) <= 3*4096 {
		t.Fatalf("数据库只有 %d 字节，没有中间页可覆盖", len(data))
	}
	page := make([]byte, 4096)
	for i := range page {
		page[i] = byte(i*7 + 3)
	}
	copy(data[2*4096:], page)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("覆盖中间一页：%v", err)
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("覆盖中间一页之后 checkDatabase 成功了")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("覆盖中间一页返回 %T：%v，想要 corruptError", err, err)
	}
	if corrupt.Reason == "" || corrupt.Reason == "ok" {
		t.Errorf("corruptError.Reason = %q，想要第一条完整性检查原因", corrupt.Reason)
	}
	if strings.Contains(strings.ToLower(corrupt.Reason), "not a database") {
		t.Errorf("覆盖中间一页被报成不是数据库：%q", corrupt.Reason)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(data, after) {
		t.Errorf("损坏的数据库文件被改动了")
	}
}

// TestDBCheckCorruptWithWALBytesUnchanged checks that a corrupted database with a WAL present is reported as corrupt and that both files keep their exact bytes.
func TestDBCheckCorruptWithWALBytesUnchanged(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "state.db")
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(src))
	if err := handle.Exec("CREATE TABLE small (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("建立 small 表：%v", err)
	}
	if err := handle.Exec("CREATE TABLE big (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("建立 big 表：%v", err)
	}
	if err := handle.Exec("INSERT INTO small (body) VALUES (?)", "small old").Error; err != nil {
		t.Fatalf("写入 small：%v", err)
	}
	for range 40 {
		if err := handle.Exec("INSERT INTO big (body) VALUES (?)", strings.Repeat("z", 1000)).Error; err != nil {
			t.Fatalf("写入 big：%v", err)
		}
	}
	dbCheckTestClose(t, pool)

	writer, writePool := dbCheckTestOpenUncheckpointed(t, src)
	if err := writer.Exec("INSERT INTO small (body) VALUES (?)", "small new").Error; err != nil {
		t.Fatalf("写入 small 产生 WAL：%v", err)
	}
	if info, err := os.Stat(src + "-wal"); err != nil {
		t.Fatalf("源库没有留下 WAL：%v", err)
	} else if info.Size() == 0 {
		t.Fatalf("源库的 WAL 是空的")
	}

	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, writePool)

	data := dbCheckTestRead(t, dst)
	if len(data) <= 3*4096 {
		t.Fatalf("数据库只有 %d 字节，没有中间页可覆盖", len(data))
	}
	page := make([]byte, 4096)
	for i := range page {
		page[i] = byte(i*13 + 1)
	}
	copy(data[2*4096:], page)
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("覆盖带 WAL 库的中间一页：%v", err)
	}
	dbBefore := dbCheckTestRead(t, dst)
	walBefore := dbCheckTestRead(t, dst+"-wal")

	err := checkDatabase(context.Background(), dst, nil)
	if err == nil {
		t.Fatalf("带 WAL 的损坏库检查成功了")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("带 WAL 的损坏库返回 %T：%v，想要 corruptError", err, err)
	}
	if after := dbCheckTestRead(t, dst); !bytes.Equal(dbBefore, after) {
		t.Errorf("检查之后损坏库的数据库文件字节变了")
	}
	if after := dbCheckTestRead(t, dst+"-wal"); !bytes.Equal(walBefore, after) {
		t.Errorf("检查之后损坏库的 WAL 字节变了")
	}
}

// TestDBCheckMovedDatabaseStaleWAL checks that a remaining WAL without its database lets the check pass as a new database and does not affect the new database created afterwards.
func TestDBCheckMovedDatabaseStaleWAL(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "state.db")
	handle, pool := dbCheckTestOpenUncheckpointed(t, src)
	if err := handle.Exec("CREATE TABLE oldtable (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("建立 oldtable：%v", err)
	}
	if err := handle.Exec("INSERT INTO oldtable (body) VALUES (?)", "old data").Error; err != nil {
		t.Fatalf("写入 oldtable：%v", err)
	}
	if info, err := os.Stat(src + "-wal"); err != nil {
		t.Fatalf("源库没有留下 WAL：%v", err)
	} else if info.Size() == 0 {
		t.Fatalf("源库的 WAL 是空的")
	}

	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, pool)

	if err := checkDatabase(context.Background(), dst, nil); err != nil {
		t.Fatalf("数据库移走只剩 WAL 时 checkDatabase 失败：%v", err)
	}

	newHandle, newPool := dbCheckTestOpenDSN(t, dbtx.DSN(dst))
	defer dbCheckTestClose(t, newPool)
	var tables []string
	if err := newHandle.Raw("SELECT name FROM sqlite_master WHERE type = 'table'").Scan(&tables).Error; err != nil {
		t.Fatalf("查询新建库的表：%v", err)
	}
	if len(tables) != 0 {
		t.Errorf("新建的库有表 %v，旧 WAL 被用上了", tables)
	}
	if err := newHandle.Exec("CREATE TABLE newtable (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("在新建的库里建表：%v", err)
	}
	if err := newHandle.Exec("INSERT INTO newtable (body) VALUES (?)", "new data").Error; err != nil {
		t.Fatalf("在新建的库里写入：%v", err)
	}
	var body string
	if err := newHandle.Raw("SELECT body FROM newtable LIMIT 1").Scan(&body).Error; err != nil {
		t.Fatalf("读取新建的库：%v", err)
	}
	if body != "new data" {
		t.Errorf("新建的库读出的内容 = %q，想要 %q", body, "new data")
	}
}

// TestDBCheckSpecialPath checks that a database path with spaces, Chinese characters and a question mark is handled and named correctly.
func TestDBCheckSpecialPath(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "数据 目录 ?")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("建立特殊路径目录：%v", err)
	}
	path := filepath.Join(dir, "state 账 ? 库.db")
	dbCheckTestCreateDB(t, path, true, []migrationID{{Module: "ledger", File: "0001_init.sql"}}, 5)
	if err := checkDatabase(context.Background(), path, []migrationID{{Module: "ledger", File: "0001_init.sql"}}); err != nil {
		t.Fatalf("特殊路径 checkDatabase: %v", err)
	}

	data := dbCheckTestRead(t, path)
	copy(data, bytes.Repeat([]byte("not sqlite "), len(data)/len("not sqlite ")+1))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("覆盖特殊路径数据库的文件头：%v", err)
	}
	err := checkDatabase(context.Background(), path, nil)
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("特殊路径损坏库返回 %T：%v，想要 corruptError", err, err)
	}
	if corrupt.Path != path {
		t.Errorf("corruptError.Path = %q，想要 %q", corrupt.Path, path)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("错误说明 %q 里没有完整路径 %q", err.Error(), path)
	}
}

// TestDBCheckMigrationRecords checks that the migration record comparison passes when known catches up and lists every unknown record otherwise.
func TestDBCheckMigrationRecords(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		withTable   bool
		records     []migrationID
		known       []migrationID
		wantUnknown []migrationID
	}{
		{
			name:      "no table",
			withTable: false,
			known:     []migrationID{{Module: "ledger", File: "0001_init.sql"}},
		},
		{
			name:      "no records",
			withTable: true,
			known:     []migrationID{{Module: "ledger", File: "0001_init.sql"}},
		},
		{
			name:      "same records",
			withTable: true,
			records:   []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			known:     []migrationID{{Module: "ledger", File: "0001_init.sql"}},
		},
		{
			name:      "new migrations",
			withTable: true,
			records:   []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			known: []migrationID{
				{Module: "ledger", File: "0001_init.sql"},
				{Module: "ledger", File: "0002_more.sql"},
			},
		},
		{
			name:        "extra file",
			withTable:   true,
			records:     []migrationID{{Module: "ledger", File: "0001_init.sql"}, {Module: "ledger", File: "0009_extra.sql"}},
			known:       []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			wantUnknown: []migrationID{{Module: "ledger", File: "0009_extra.sql"}},
		},
		{
			name:        "extra module",
			withTable:   true,
			records:     []migrationID{{Module: "ledger", File: "0001_init.sql"}, {Module: "notify", File: "0001_notices.sql"}},
			known:       []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			wantUnknown: []migrationID{{Module: "notify", File: "0001_notices.sql"}},
		},
		{
			name:      "extra file and module",
			withTable: true,
			records: []migrationID{
				{Module: "ledger", File: "0001_init.sql"},
				{Module: "ledger", File: "0002_more.sql"},
				{Module: "notify", File: "0001_notices.sql"},
			},
			known: []migrationID{{Module: "ledger", File: "0001_init.sql"}},
			wantUnknown: []migrationID{
				{Module: "ledger", File: "0002_more.sql"},
				{Module: "notify", File: "0001_notices.sql"},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "state.db")
			dbCheckTestCreateDB(t, path, c.withTable, c.records, 3)
			before := dbCheckTestRead(t, path)

			err := checkDatabase(context.Background(), path, c.known)
			if len(c.wantUnknown) == 0 {
				if err != nil {
					t.Fatalf("checkDatabase: %v", err)
				}
			} else {
				if err == nil {
					t.Fatalf("checkDatabase 通过了，想要 unknownMigrationError")
				}
				var unknown *unknownMigrationError
				if !errors.As(err, &unknown) {
					t.Fatalf("checkDatabase 返回 %T：%v，想要 unknownMigrationError", err, err)
				}
				if unknown.Path != path {
					t.Errorf("unknownMigrationError.Path = %q，想要 %q", unknown.Path, path)
				}
				if !reflect.DeepEqual(unknown.Unknown, c.wantUnknown) {
					t.Errorf("Unknown = %+v，想要 %+v", unknown.Unknown, c.wantUnknown)
				}
				for _, id := range c.wantUnknown {
					for _, want := range []string{id.Module, id.File} {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("错误说明 %q 里没有 %q", err.Error(), want)
						}
					}
				}
				for _, want := range []string{"没有改动数据库", "新版本"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("错误说明 %q 里没有 %q", err.Error(), want)
					}
				}
			}
			if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
				t.Errorf("检查之后数据库文件的字节变了")
			}
		})
	}
}

// TestDBCheckDeclaredMigrations checks that declared migrations are collected from each module's sqlite subdirectory and that invalid entries are refused.
func TestDBCheckDeclaredMigrations(t *testing.T) {
	t.Parallel()

	modules := []core.Module{
		{
			Name: "ledger",
			Resources: []any{
				"not a migration resource",
				db.Migrations{FS: fstest.MapFS{
					"sqlite/0002_more.sql":   &fstest.MapFile{Data: []byte("SELECT 2;")},
					"sqlite/0001_init.sql":   &fstest.MapFile{Data: []byte("SELECT 1;")},
					"postgres/0001_init.sql": &fstest.MapFile{Data: []byte("SELECT 9;")},
				}},
			},
		},
		{
			Name: "notify",
			Resources: []any{
				db.Migrations{FS: fstest.MapFS{
					"sqlite/0001_notices.sql": &fstest.MapFile{Data: []byte("SELECT 3;")},
				}},
			},
		},
		{
			Name: "external",
			Resources: []any{
				db.Migrations{FS: fstest.MapFS{
					"postgres/0001_only.sql": &fstest.MapFile{Data: []byte("SELECT 4;")},
				}},
			},
		},
		{Name: "nil fs", Resources: []any{db.Migrations{}}},
		{Name: "session"},
	}
	got, err := declaredMigrations(modules)
	if err != nil {
		t.Fatalf("declaredMigrations: %v", err)
	}
	want := []migrationID{
		{Module: "ledger", File: "0001_init.sql"},
		{Module: "ledger", File: "0002_more.sql"},
		{Module: "notify", File: "0001_notices.sql"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("declaredMigrations = %+v，想要 %+v", got, want)
	}

	t.Run("invalid entry", func(t *testing.T) {
		t.Parallel()
		_, err := declaredMigrations([]core.Module{{
			Name: "bad",
			Resources: []any{db.Migrations{FS: fstest.MapFS{
				"sqlite/README.txt": &fstest.MapFile{Data: []byte("not a migration")},
			}}},
		}})
		if err == nil {
			t.Fatalf("declaredMigrations 接受了非 .sql 文件")
		}
	})
}

// TestDBCheckConfirmCorruption checks the orders used to confirm damage: it only reports corruption after both files read in full and the repeated check reports damage again.
func TestDBCheckConfirmCorruption(t *testing.T) {
	t.Parallel()

	const path = "/tmp/state.db"
	readFailure := errors.New("input/output error")
	cases := []struct {
		name        string
		checkErrs   []error
		readErr     error
		wantErr     error
		wantCorrupt bool
		wantReason  string
		wantChecks  int
		wantReads   int
	}{
		{
			name:       "damaged and unreadable",
			checkErrs:  []error{&corruptError{Path: path, Reason: "first damage"}},
			readErr:    readFailure,
			wantErr:    readFailure,
			wantChecks: 1,
			wantReads:  1,
		},
		{
			name:       "damaged, readable, second passes",
			checkErrs:  []error{&corruptError{Path: path, Reason: "first damage"}, nil},
			wantChecks: 2,
			wantReads:  2,
		},
		{
			name:        "damaged twice",
			checkErrs:   []error{&corruptError{Path: path, Reason: "first damage"}, &corruptError{Path: path, Reason: "second damage"}},
			wantCorrupt: true,
			wantReason:  "second damage",
			wantChecks:  2,
			wantReads:   2,
		},
		{
			name:       "passes at first",
			checkErrs:  []error{nil},
			wantChecks: 1,
			wantReads:  0,
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			checks := 0
			var readPaths []string
			check := func(context.Context) error {
				err := c.checkErrs[checks]
				checks++
				return err
			}
			read := func(_ context.Context, filePath string) error {
				readPaths = append(readPaths, filePath)
				if c.readErr != nil {
					return fmt.Errorf("读取数据库文件 %s 失败：%w", filePath, c.readErr)
				}
				return nil
			}
			err := confirmCorruption(context.Background(), path, check, read)
			if checks != c.wantChecks {
				t.Errorf("检查次数 = %d，想要 %d", checks, c.wantChecks)
			}
			var wantPaths []string
			if c.wantReads > 0 {
				wantPaths = []string{path, path + "-wal"}[:c.wantReads]
			}
			if !reflect.DeepEqual(readPaths, wantPaths) {
				t.Errorf("普通读的路径 = %q，想要 %q", readPaths, wantPaths)
			}
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("confirmCorruption = %v，想要包含 %v", err, c.wantErr)
				}
				var corrupt *corruptError
				if errors.As(err, &corrupt) {
					t.Fatalf("读不通被报成了损坏：%v", err)
				}
				if !strings.Contains(err.Error(), path) {
					t.Errorf("错误 %q 没有写明路径 %q", err, path)
				}
				return
			}
			if c.wantCorrupt {
				var corrupt *corruptError
				if !errors.As(err, &corrupt) {
					t.Fatalf("confirmCorruption 返回 %T：%v，想要 corruptError", err, err)
				}
				if corrupt.Path != path || corrupt.Reason != c.wantReason {
					t.Errorf("corruptError = %+v，想要 path %q、reason %q", corrupt, path, c.wantReason)
				}
				return
			}
			if err != nil {
				t.Fatalf("confirmCorruption: %v", err)
			}
		})
	}
}

// TestDBCheckHotJournalNotCorrupt checks that a rollback journal left by an interrupted first start returns an ordinary error with the journal path and recovery steps without touching the files.
func TestDBCheckHotJournalNotCorrupt(t *testing.T) {
	t.Parallel()

	path := dbCheckTestCopyWithHotJournal(t)
	dbBefore := dbCheckTestRead(t, path)
	journalPath := path + "-journal"
	journalBefore := dbCheckTestRead(t, journalPath)
	if len(journalBefore) == 0 {
		t.Fatalf("回滚日志是空的")
	}

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("有未回滚的回滚日志时 checkDatabase 成功了")
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("中断首次启动留下的回滚日志被报成了损坏：%v", err)
	}
	text := err.Error()
	for _, want := range []string{path, journalPath, "中断", "移走"} {
		if !strings.Contains(text, want) {
			t.Errorf("错误说明 %q 里没有 %q", text, want)
		}
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(dbBefore, after) {
		t.Errorf("检查之后数据库文件字节变了")
	}
	if after := dbCheckTestRead(t, journalPath); !bytes.Equal(journalBefore, after) {
		t.Errorf("检查之后回滚日志字节变了")
	}
}

func dbCheckTestCopyWithHotJournal(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "state.db")
	dsn := (&url.URL{Scheme: "file", Path: src}).String() + "?mode=rwc&_pragma=journal_mode(DELETE)&_pragma=busy_timeout(5000)"
	handle, pool := dbCheckTestOpenDSN(t, dsn)
	pool.SetMaxOpenConns(1)
	closed := false
	defer func() {
		if !closed {
			_ = pool.Close()
		}
	}()
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("建立 notes 表：%v", err)
	}
	for i := range 20 {
		if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", fmt.Sprintf("%04d-%s", i, strings.Repeat("a", 1000))).Error; err != nil {
			t.Fatalf("写入 notes：%v", err)
		}
	}
	if err := handle.Exec("PRAGMA cache_size=1").Error; err != nil {
		t.Fatalf("设置 cache_size：%v", err)
	}
	tx := handle.Begin()
	if tx.Error != nil {
		t.Fatalf("开始事务：%v", tx.Error)
	}
	if err := tx.Exec("UPDATE notes SET body = ?", strings.Repeat("b", 4000)).Error; err != nil {
		t.Fatalf("事务中写入：%v", err)
	}
	info, err := os.Stat(src + "-journal")
	if err != nil {
		t.Fatalf("事务进行中没有回滚日志：%v", err)
	}
	if info.Size() <= 512 {
		t.Fatalf("事务进行中的回滚日志只有 %d 字节，没有包含原页", info.Size())
	}
	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-journal", dst+"-journal")
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("回滚事务：%v", err)
	}
	dbCheckTestClose(t, pool)
	closed = true
	return dst
}

const dbCheckCancelProbeFunc = "devflow_dbcheck_cancel_probe"

var (
	dbCheckCancelProbeMu     sync.Mutex
	dbCheckCancelProbeCancel context.CancelFunc
)

func init() {
	if err := gosqlite.RegisterDeterministicScalarFunction(dbCheckCancelProbeFunc, 1, dbCheckCancelProbe); err != nil {
		panic(fmt.Sprintf("注册取消测试函数 %s 失败：%v", dbCheckCancelProbeFunc, err))
	}
}

func dbCheckCancelProbe(_ *gosqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	dbCheckCancelProbeMu.Lock()
	cancel := dbCheckCancelProbeCancel
	dbCheckCancelProbeCancel = nil
	dbCheckCancelProbeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return nil, nil
}

// TestDBCheckCancelDuringIntegrityCheck checks that cancelling while the integrity check runs returns context.Canceled, not a corruption error, and leaves the database unchanged.
func TestDBCheckCancelDuringIntegrityCheck(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateCancelDB(t, path)
	before := dbCheckTestRead(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dbCheckCancelProbeMu.Lock()
	dbCheckCancelProbeCancel = cancel
	dbCheckCancelProbeMu.Unlock()
	t.Cleanup(func() {
		dbCheckCancelProbeMu.Lock()
		dbCheckCancelProbeCancel = nil
		dbCheckCancelProbeMu.Unlock()
	})

	start := time.Now()
	err := checkDatabase(ctx, path, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("取消后 checkDatabase 成功了")
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("取消被报成了数据库损坏：%v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后的错误 = %v，想要 context.Canceled", err)
	}
	if elapsed > 4*time.Second {
		t.Errorf("取消后用了 %v 才返回，想要很快返回", elapsed)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(before, after) {
		t.Errorf("取消之后数据库文件字节变了")
	}
}

func dbCheckTestCreateCancelDB(t *testing.T, path string) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	defer dbCheckTestClose(t, pool)
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("建立 notes 表：%v", err)
	}
	if err := handle.Exec("WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x < 20) INSERT INTO notes(body) SELECT printf('%064d', x) FROM seq").Error; err != nil {
		t.Fatalf("写入 notes：%v", err)
	}
	if err := handle.Exec("CREATE INDEX idx_notes_probe ON notes(" + dbCheckCancelProbeFunc + "(body))").Error; err != nil {
		t.Fatalf("建立表达式索引：%v", err)
	}
}

// TestDBCheckUnsupportedFileFormatCorrupt checks that a damaged schema format number is reported as corruption.
func TestDBCheckUnsupportedFileFormatCorrupt(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	data := dbCheckTestRead(t, path)
	if len(data) <= 47 {
		t.Fatalf("数据库文件只有 %d 字节", len(data))
	}
	data[47] = 0xee
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("改写文件头的格式号：%v", err)
	}
	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("格式号损坏的数据库检查成功了")
	}
	var corrupt *corruptError
	if !errors.As(err, &corrupt) {
		t.Fatalf("格式号损坏返回 %T：%v，想要 corruptError", err, err)
	}
	if corrupt.Path != path {
		t.Errorf("corruptError.Path = %q，想要 %q", corrupt.Path, path)
	}
	if !strings.Contains(strings.ToLower(corrupt.Reason), "unsupported file format") {
		t.Errorf("corruptError.Reason = %q，想要写明 unsupported file format", corrupt.Reason)
	}
	if after := dbCheckTestRead(t, path); !bytes.Equal(data, after) {
		t.Errorf("检查之后损坏的数据库文件字节变了")
	}
}

// TestDBCheckSQLiteCorruptCodeClass pins which SQLite main error codes count as damage.
func TestDBCheckSQLiteCorruptCodeClass(t *testing.T) {
	t.Parallel()

	for _, code := range []int{11, 26, 267} {
		if !isSQLiteCorruptCode(code) {
			t.Errorf("isSQLiteCorruptCode(%d) = false，想要 true", code)
		}
	}
	for _, code := range []int{1, 5, 10, 14, 776, 8458} {
		if isSQLiteCorruptCode(code) {
			t.Errorf("isSQLiteCorruptCode(%d) = true，想要 false", code)
		}
	}
	if !isSQLiteCorruptError(1, "SQL logic error: unsupported file format (1)") {
		t.Errorf("unsupported file format 没有被归为损坏")
	}
	if isSQLiteCorruptError(1, "SQL logic error: no such table: x (1)") {
		t.Errorf("其他主码为 1 的错误被归为损坏")
	}
}

// TestDBCheckIntegrityResultClassification checks that every non-ok result row is a damage candidate regardless of the wording SQLite puts in it.
func TestDBCheckIntegrityResultClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		rows        []string
		wantCorrupt bool
		wantReason  string
	}{
		{
			name:        "failed to get page",
			rows:        []string{"*** in database main ***\nTree 2 page 42: failed to get page 42"},
			wantCorrupt: true,
			wantReason:  "Tree 2 page 42: failed to get page 42",
		},
		{
			name:        "error code 8458",
			rows:        []string{"Tree 2 page 42: unable to get the page. error code=8458"},
			wantCorrupt: true,
			wantReason:  "Tree 2 page 42: unable to get the page. error code=8458",
		},
		{
			name:        "error code 1",
			rows:        []string{"read failure error code=1"},
			wantCorrupt: true,
			wantReason:  "read failure error code=1",
		},
		{
			name:        "code 11",
			rows:        []string{"*** in database main ***\nTree 2 page 4: btreeInitPage() returns error code 11"},
			wantCorrupt: true,
			wantReason:  "Tree 2 page 4: btreeInitPage() returns error code 11",
		},
		{
			name:        "code 26",
			rows:        []string{"not a database error code=26"},
			wantCorrupt: true,
			wantReason:  "not a database error code=26",
		},
		{
			name:        "first non-ok row wins",
			rows:        []string{"wrong # of entries in index tk", "Tree 2 page 4: btreeInitPage() returns error code 267"},
			wantCorrupt: true,
			wantReason:  "wrong # of entries in index tk",
		},
		{
			name:        "ok",
			rows:        []string{"ok"},
			wantCorrupt: false,
		},
		{
			name:        "empty rows",
			rows:        nil,
			wantCorrupt: false,
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reason, corrupt := firstIntegrityFailure(c.rows)
			if corrupt != c.wantCorrupt {
				t.Fatalf("firstIntegrityFailure = (%q, %v)，想要 corrupt 为 %v", reason, corrupt, c.wantCorrupt)
			}
			if corrupt && reason != c.wantReason {
				t.Errorf("reason = %q，想要 %q", reason, c.wantReason)
			}
		})
	}
}

// TestDBCheckDirectoryPathNotCorrupt checks that a directory at the database path returns an ordinary error rather than corruption.
func TestDBCheckDirectoryPathNotCorrupt(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("建立目录：%v", err)
	}
	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("数据库路径是目录时 checkDatabase 成功了")
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("数据库路径是目录被报成了损坏：%v", err)
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "目录") {
		t.Errorf("错误说明 %q 没有写明目录路径和原因", err.Error())
	}
}

// TestDBCheckWALDamageAccepted records that SQLite ignores damage in the WAL and the check still passes.
func TestDBCheckWALDamageAccepted(t *testing.T) {
	t.Parallel()

	path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
		if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
			t.Fatalf("建立 notes 表：%v", err)
		}
		if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
			t.Fatalf("写入 notes：%v", err)
		}
	})
	walPath := path + "-wal"
	wal := dbCheckTestRead(t, walPath)
	if len(wal) == 0 {
		t.Fatalf("WAL 是空的")
	}
	wal[0] ^= 0xff
	if err := os.WriteFile(walPath, wal, 0o600); err != nil {
		t.Fatalf("损坏 WAL 头：%v", err)
	}
	if err := checkDatabase(context.Background(), path, nil); err != nil {
		t.Fatalf("按裁定，WAL 损坏时完整性检查应通过：%v", err)
	}
}

// TestDBCheckWriteVersionDamageAccepted records that a damaged write-version header byte passes the check.
func TestDBCheckWriteVersionDamageAccepted(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	data := dbCheckTestRead(t, path)
	if len(data) <= 18 {
		t.Fatalf("数据库文件只有 %d 字节", len(data))
	}
	data[18] = 0xee
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("改写写版本号：%v", err)
	}
	if err := checkDatabase(context.Background(), path, nil); err != nil {
		t.Fatalf("按裁定，写版本号损坏时完整性检查应通过：%v", err)
	}
}

// TestDBCheckUnreadableFileNotCorrupt checks that an unreadable database file returns an ordinary error rather than a corruption error.
func TestDBCheckUnreadableFileNotCorrupt(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("以 root 运行时跳过：root 不受文件权限限制")
	}
	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("去掉数据库文件的读权限：%v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(path, 0o600)
	})

	err := checkDatabase(context.Background(), path, nil)
	if err == nil {
		t.Fatalf("没有读权限的数据库检查成功了")
	}
	dbCheckTestAssertOrdinaryPermissionError(t, err, path)
}

// TestDBCheckPermissionErrors checks that unreadable sidecars and an unwritable data directory return ordinary permission errors naming the failing path.
func TestDBCheckPermissionErrors(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("以 root 运行时跳过：root 不受文件权限限制")
	}

	t.Run("unreadable WAL", func(t *testing.T) {
		t.Parallel()
		path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
			if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
				t.Fatalf("建立 notes 表：%v", err)
			}
			if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
				t.Fatalf("写入 notes：%v", err)
			}
		})
		walPath := path + "-wal"
		if err := os.Chmod(walPath, 0o000); err != nil {
			t.Fatalf("去掉 WAL 的读权限：%v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(walPath, 0o600)
		})
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("WAL 没有读权限时 checkDatabase 成功了")
		}
		dbCheckTestAssertOrdinaryPermissionError(t, err, walPath)
	})

	t.Run("unwritable directory with clean database", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "state.db")
		dbCheckTestCreateDB(t, path, false, nil, 5)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("把数据目录设为不可写：%v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(dir, 0o700)
		})
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("数据目录不可写时 checkDatabase 成功了")
		}
		dbCheckTestAssertOrdinaryPermissionError(t, err, dir)
	})

	t.Run("unwritable directory with WAL", func(t *testing.T) {
		t.Parallel()
		path := dbCheckTestCopyUncheckpointed(t, func(handle *gorm.DB) {
			if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
				t.Fatalf("建立 notes 表：%v", err)
			}
			if err := handle.Exec("INSERT INTO notes(body) VALUES (?)", "wal content").Error; err != nil {
				t.Fatalf("写入 notes：%v", err)
			}
		})
		dir := filepath.Dir(path)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("把数据目录设为不可写：%v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(dir, 0o700)
		})
		err := checkDatabase(context.Background(), path, nil)
		if err == nil {
			t.Fatalf("数据目录不可写且带 WAL 时 checkDatabase 成功了")
		}
		dbCheckTestAssertOrdinaryPermissionError(t, err, dir)
	})
}

func dbCheckTestAssertOrdinaryPermissionError(t *testing.T, err error, wantPath string) {
	t.Helper()
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("权限错误被报成了数据库损坏：%v", err)
	}
	text := err.Error()
	if !strings.Contains(text, wantPath) {
		t.Errorf("错误说明 %q 里没有实际出错的路径 %q", text, wantPath)
	}
	lower := strings.ToLower(text)
	if !errors.Is(err, fs.ErrPermission) && !strings.Contains(lower, "permission denied") {
		t.Errorf("错误 %q 既不满足 errors.Is(fs.ErrPermission) 也不含 permission denied", text)
	}
	if strings.Contains(lower, "out of memory") {
		t.Errorf("错误说明里出现了 out of memory：%q", text)
	}
}

// TestDBCheckCanceledContext checks that a canceled context makes the check return its cancellation error rather than a corruption error.
func TestDBCheckCanceledContext(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCreateDB(t, path, false, nil, 5)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := checkDatabase(ctx, path, nil)
	if err == nil {
		t.Fatalf("ctx 已取消时 checkDatabase 成功了")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("checkDatabase 错误 = %v，想要 context.Canceled", err)
	}
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		t.Fatalf("ctx 取消被报成了数据库损坏：%v", err)
	}
}

func dbCheckTestCopyUncheckpointed(t *testing.T, setup func(handle *gorm.DB)) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "state.db")
	handle, pool := dbCheckTestOpenUncheckpointed(t, src)
	setup(handle)
	info, err := os.Stat(src + "-wal")
	if err != nil {
		t.Fatalf("源库没有留下 WAL：%v", err)
	}
	if info.Size() == 0 {
		t.Fatalf("源库的 WAL 是空的")
	}
	dst := filepath.Join(t.TempDir(), "state.db")
	dbCheckTestCopy(t, src, dst)
	dbCheckTestCopy(t, src+"-wal", dst+"-wal")
	dbCheckTestClose(t, pool)
	return dst
}

func dbCheckTestOpenDSN(t *testing.T, dsn string) (*gorm.DB, *sql.DB) {
	t.Helper()
	handle, err := gorm.Open(sqlite.Dialector(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	pool, err := handle.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	return handle, pool
}

func dbCheckTestOpenUncheckpointed(t *testing.T, path string) (*gorm.DB, *sql.DB) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	pool.SetMaxOpenConns(1)
	if err := handle.Exec("PRAGMA wal_autocheckpoint=0").Error; err != nil {
		t.Fatalf("关闭自动检查点：%v", err)
	}
	return handle, pool
}

func dbCheckTestClose(t *testing.T, pool *sql.DB) {
	t.Helper()
	if err := pool.Close(); err != nil {
		t.Fatalf("关闭数据库：%v", err)
	}
}

func dbCheckTestCreateDB(t *testing.T, path string, withRecordTable bool, records []migrationID, notes int) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	defer dbCheckTestClose(t, pool)
	if err := handle.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("建立 notes 表：%v", err)
	}
	for i := range notes {
		if err := handle.Exec("INSERT INTO notes (body) VALUES (?)", fmt.Sprintf("note %d", i)).Error; err != nil {
			t.Fatalf("写入 notes：%v", err)
		}
	}
	if withRecordTable {
		dbCheckTestInsertRecords(t, handle, records)
	}
}

func dbCheckTestCreateLargeDB(t *testing.T, path string, rows int) {
	t.Helper()
	handle, pool := dbCheckTestOpenDSN(t, dbtx.DSN(path))
	defer dbCheckTestClose(t, pool)
	if err := handle.Exec("CREATE TABLE big (id INTEGER PRIMARY KEY, body TEXT)").Error; err != nil {
		t.Fatalf("建立 big 表：%v", err)
	}
	for range rows {
		if err := handle.Exec("INSERT INTO big (body) VALUES (?)", strings.Repeat("x", 1000)).Error; err != nil {
			t.Fatalf("写入 big：%v", err)
		}
	}
}

func dbCheckTestInsertRecords(t *testing.T, handle *gorm.DB, records []migrationID) {
	t.Helper()
	err := handle.Exec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`).Error
	if err != nil {
		t.Fatalf("建立 db_migrations 表：%v", err)
	}
	for _, record := range records {
		err := handle.Exec(
			"INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)",
			record.Module, record.File, time.Now().UTC(),
		).Error
		if err != nil {
			t.Fatalf("写入迁移记录：%v", err)
		}
	}
}

func dbCheckTestCopy(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("读取 %s：%v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("写入 %s：%v", dst, err)
	}
}

func dbCheckTestRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s：%v", path, err)
	}
	return data
}

func dbCheckTestReadIfExists(t *testing.T, path string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("读取 %s：%v", path, err)
	}
	return data, true
}
