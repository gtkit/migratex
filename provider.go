package migrate

import (
	"fmt"
	"os"
	"strings"

	"github.com/gtkit/migratex/migration"
	"github.com/pressly/goose/v3"
)

// openProvider 构建 goose Provider.
// 必须在每个命令执行内按需调用：goose 的版本表创建受 Provider 实例级
// sync.Once 守卫，fresh 删表后复用旧实例会失效.
// 注意不要调用 Provider.Close：它会关闭传入的 *sql.DB，而该连接池归调用方（gorm）所有.
func openProvider(cfg *config) (*goose.Provider, error) {
	sqlDB, err := cfg.db.DB()
	if err != nil {
		return nil, fmt.Errorf("get *sql.DB from gorm: %w", err)
	}

	locker := newMySQLSessionLocker(migration.CurrentDatabase(cfg.db), goose.DefaultTablename, cfg.logger)
	p, err := goose.NewProvider(goose.DialectMySQL, sqlDB, os.DirFS(cfg.migrationDir),
		goose.WithSessionLocker(locker),
		goose.WithLogger(&gooseLoggerAdapter{logger: cfg.logger}),
	)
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
