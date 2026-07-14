package migrate

import (
	"fmt"
	"os"
	"strings"

	"github.com/gtkit/migratex/migration"
	"github.com/pressly/goose/v3"
)

// openProvider 构建带迁移锁的 goose Provider.
func openProvider(cfg *config) (migrationProvider, error) {
	return cfg.providerOpener(cfg, true)
}

// newGooseProvider 构建 goose Provider；withLock=false 供 fresh 在已手工持锁时使用——
// MySQL GET_LOCK 跨连接不可重入，锁内再经 SessionLocker 获取同名锁会自我死锁.
// 必须在每个命令执行内按需调用：goose 的版本表创建受 Provider 实例级
// sync.Once 守卫，fresh 删表后复用旧实例会失效.
// 注意不要调用 Provider.Close：它会关闭传入的 *sql.DB，而该连接池归调用方（gorm）所有.
func newGooseProvider(cfg *config, withLock bool) (migrationProvider, error) {
	sqlDB, err := cfg.db.DB()
	if err != nil {
		return nil, fmt.Errorf("get *sql.DB from gorm: %w", err)
	}

	opts := []goose.ProviderOption{
		goose.WithLogger(&gooseLoggerAdapter{logger: cfg.logger}),
	}
	if withLock {
		locker := newMySQLSessionLocker(migration.CurrentDatabase(cfg.db), goose.DefaultTablename, cfg.logger)
		opts = append(opts, goose.WithSessionLocker(locker))
	}
	p, err := goose.NewProvider(goose.DialectMySQL, sqlDB, os.DirFS(cfg.migrationDir), opts...)
	if err != nil {
		return nil, fmt.Errorf("collect migrations in %s: %w", cfg.migrationDir, err)
	}
	return p, nil
}

// gooseLoggerAdapter 将 goose.Logger 适配到 migration.Logger.
type gooseLoggerAdapter struct {
	logger migration.Logger
}

func (g *gooseLoggerAdapter) Printf(format string, v ...any) {
	g.logger.Info(strings.TrimSpace(fmt.Sprintf(format, v...)))
}

// Fatalf 降级为 Error 日志：库代码不允许第三方依赖终止进程，
// 失败最终会通过 goose API 的 error 返回值暴露给调用方.
func (g *gooseLoggerAdapter) Fatalf(format string, v ...any) {
	g.logger.Error(strings.TrimSpace(fmt.Sprintf(format, v...)))
}
