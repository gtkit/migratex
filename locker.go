package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/gtkit/migratex/migration"
)

const (
	// mysqlLockNameMax 是 MySQL GET_LOCK 锁名的长度上限（MySQL 5.7+ 强制）.
	mysqlLockNameMax = 64
	// defaultLockWaitSeconds 是 context 无截止时间时的 GET_LOCK 等待秒数.
	defaultLockWaitSeconds = 60
	lockReleaseTimeout     = 5 * time.Second
)

// mysqlSessionLocker 基于 MySQL GET_LOCK/RELEASE_LOCK 实现 goose 的 lock.SessionLocker.
// goose 保证 SessionLock/SessionUnlock 在同一连接上调用，天然满足 GET_LOCK 的连接绑定要求.
type mysqlSessionLocker struct {
	lockName string
	logger   migration.Logger
}

func newMySQLSessionLocker(dbName, tableName string, logger migration.Logger) *mysqlSessionLocker {
	return &mysqlSessionLocker{
		lockName: deriveLockName(dbName, tableName),
		logger:   logger,
	}
}

// deriveLockName 由数据库名与版本表名稳定派生锁名.
// GET_LOCK 的锁名是服务器级全局命名空间，必须包含数据库名以隔离同实例上的不同库；
// 超过 64 字符时截断并追加 FNV-64a 哈希，保证稳定且不碰撞.
func deriveLockName(dbName, tableName string) string {
	name := fmt.Sprintf("migratex:%s:%s", dbName, tableName)
	if len(name) <= mysqlLockNameMax {
		return name
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	suffix := fmt.Sprintf(":%x", h.Sum64())
	return name[:mysqlLockNameMax-len(suffix)] + suffix
}

// SessionLock 获取 advisory lock，等待时长由 ctx 截止时间推导.
func (l *mysqlSessionLocker) SessionLock(ctx context.Context, conn *sql.Conn) error {
	timeout := lockWaitSeconds(ctx)
	var result sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", l.lockName, timeout).Scan(&result); err != nil {
		return fmt.Errorf("acquire mysql advisory lock %q: %w", l.lockName, err)
	}
	// GET_LOCK 返回 1 成功、0 超时、NULL 出错.
	if !result.Valid || result.Int64 != 1 {
		return fmt.Errorf("acquire mysql advisory lock %q: not acquired within %ds (another migration may be running)", l.lockName, timeout)
	}
	return nil
}

// SessionUnlock 释放 advisory lock，失败记录 Error 日志并返回错误.
func (l *mysqlSessionLocker) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	var result sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", l.lockName).Scan(&result); err != nil {
		l.logger.Error("release mysql advisory lock failed", "lock", l.lockName, "error", err)
		return fmt.Errorf("release mysql advisory lock %q: %w", l.lockName, err)
	}
	// RELEASE_LOCK 返回 1 已释放、0 非本会话持有、NULL 锁不存在.
	if !result.Valid || result.Int64 != 1 {
		l.logger.Error("mysql advisory lock was not held by this session at release", "lock", l.lockName)
		return fmt.Errorf("release mysql advisory lock %q: lock was not held by this session", l.lockName)
	}
	return nil
}

// lockWaitSeconds 由 ctx 截止时间推导 GET_LOCK 的等待秒数，至少 1 秒.
func lockWaitSeconds(ctx context.Context) int {
	deadline, ok := ctx.Deadline()
	if !ok {
		return defaultLockWaitSeconds
	}
	secs := int(time.Until(deadline).Seconds())
	if secs < 1 {
		return 1
	}
	return secs
}

func newLockReleaseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
}
