package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestDeriveLockNameStableAndScoped(t *testing.T) {
	a := deriveLockName("appdb", "goose_db_version")
	if a != deriveLockName("appdb", "goose_db_version") {
		t.Fatal("lock name must be deterministic")
	}
	if !strings.Contains(a, "appdb") {
		t.Fatalf("lock name should contain database name, got %q", a)
	}
	if b := deriveLockName("otherdb", "goose_db_version"); a == b {
		t.Fatal("different databases must derive different lock names")
	}
}

func TestDeriveLockNameRespectsMySQLLimit(t *testing.T) {
	long := strings.Repeat("very_long_database_name", 5)
	name := deriveLockName(long, "goose_db_version")
	if len(name) > mysqlLockNameMax {
		t.Fatalf("lock name exceeds mysql limit: %d chars", len(name))
	}
	if name != deriveLockName(long, "goose_db_version") {
		t.Fatal("hashed lock name must be deterministic")
	}
	if other := deriveLockName(long+"x", "goose_db_version"); name == other {
		t.Fatal("different long names must not collide")
	}
}

func TestLockWaitSeconds(t *testing.T) {
	if got := lockWaitSeconds(context.Background()); got != defaultLockWaitSeconds {
		t.Fatalf("no deadline should use default, got %d", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if got := lockWaitSeconds(ctx); got < 8 || got > 10 {
		t.Fatalf("expected ~10s from deadline, got %d", got)
	}

	expired, cancelExpired := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancelExpired()
	time.Sleep(time.Millisecond)
	if got := lockWaitSeconds(expired); got != 1 {
		t.Fatalf("expired deadline should clamp to 1, got %d", got)
	}
}

func TestNewLockReleaseContextKeepsValuesAndHasDeadline(t *testing.T) {
	type contextKey struct{}
	parent, cancelParent := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "value"))
	cancelParent()

	releaseCtx, cancelRelease := newLockReleaseContext(parent)
	defer cancelRelease()
	if releaseCtx.Err() != nil {
		t.Fatalf("release context must ignore parent cancellation, got %v", releaseCtx.Err())
	}
	if got := releaseCtx.Value(contextKey{}); got != "value" {
		t.Fatalf("release context must keep parent values, got %v", got)
	}
	deadline, ok := releaseCtx.Deadline()
	if !ok {
		t.Fatal("release context must have a deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > lockReleaseTimeout {
		t.Fatalf("unexpected release deadline remaining: %s", remaining)
	}
}

// sqliteConnForTest 返回一个不支持 GET_LOCK 的连接，用于覆盖锁的错误路径.
func sqliteConnForTest(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	conn, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("get conn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestSessionLockReturnsQueryError(t *testing.T) {
	locker := newMySQLSessionLocker("appdb", "goose_db_version", &recordingLogger{})
	err := locker.SessionLock(context.Background(), sqliteConnForTest(t))
	if err == nil || !strings.Contains(err.Error(), "acquire mysql advisory lock") {
		t.Fatalf("expected acquire error on non-mysql connection, got %v", err)
	}
}

func TestSessionUnlockReturnsAndLogsError(t *testing.T) {
	rec := &recordingLogger{}
	locker := newMySQLSessionLocker("appdb", "goose_db_version", rec)
	err := locker.SessionUnlock(context.Background(), sqliteConnForTest(t))
	if err == nil || !strings.Contains(err.Error(), "release mysql advisory lock") {
		t.Fatalf("expected release error on non-mysql connection, got %v", err)
	}
	if len(rec.all()) == 0 {
		t.Fatal("release failure must be logged")
	}
}

// recordingLogger 记录日志调用，供适配器断言.
type recordingLogger struct {
	mu      sync.Mutex
	entries []string
}

func (l *recordingLogger) log(level, msg string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, fmt.Sprintf("%s:%s%v", level, msg, kv))
}

func (l *recordingLogger) Info(msg string, kv ...any)  { l.log("info", msg, kv...) }
func (l *recordingLogger) Warn(msg string, kv ...any)  { l.log("warn", msg, kv...) }
func (l *recordingLogger) Error(msg string, kv ...any) { l.log("error", msg, kv...) }

func (l *recordingLogger) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

func TestGooseLoggerAdapterRoutesLevels(t *testing.T) {
	rec := &recordingLogger{}
	adapter := &gooseLoggerAdapter{logger: rec}

	adapter.Printf("applied %s\n", "20260713000100_x.sql")
	adapter.Fatalf("boom %d\n", 42)

	entries := rec.all()
	if len(entries) != 2 {
		t.Fatalf("expected 2 log entries, got %v", entries)
	}
	if !strings.HasPrefix(entries[0], "info:applied 20260713000100_x.sql") {
		t.Fatalf("Printf should map to Info without trailing newline, got %q", entries[0])
	}
	if !strings.HasPrefix(entries[1], "error:boom 42") {
		t.Fatalf("Fatalf should map to Error (never exits the process), got %q", entries[1])
	}
}
