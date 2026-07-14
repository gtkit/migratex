package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gtkit/migratex/make"
	"github.com/gtkit/migratex/migration"
	"github.com/pressly/goose/v3"
	"gorm.io/gorm"

	"github.com/spf13/cobra"
)

// Commands 是构建好的命令树集合.
// Migrate 对应 `migrate` 命令（up/down/down-to/reset/status/pretend/fresh/lint），
// Make 对应 `make` 命令（model/migration/ddl/cmd）.
// 调用方按需挂载：生产二进制可只挂 Migrate，把代码生成排除在外.
type Commands struct {
	Migrate *cobra.Command
	Make    *cobra.Command
}

// config 迁移配置（仅通过 Option 设置）.
type config struct {
	projectName    string
	db             *gorm.DB
	migrationDir   string
	modelDir       string
	repositoryDir  string
	ddlDir         string
	timeout        time.Duration
	logger         migration.Logger
	ddlModels      []any
	providerOpener providerOpener
	versionReader  versionReader
}

type migrationProvider interface {
	Up(context.Context) ([]*goose.MigrationResult, error)
	Down(context.Context) (*goose.MigrationResult, error)
	DownTo(context.Context, int64) ([]*goose.MigrationResult, error)
	ListSources() []*goose.Source
}

type providerOpener func(*config, bool) (migrationProvider, error)

type versionReader func(context.Context, *config) (map[int64]time.Time, error)

// Option 配置选项函数.
// 非法输入（空字符串、非正时长）会被忽略并保留默认值.
type Option func(*config)

// WithProjectName 设置项目名称（module path），用于代码生成的 import 路径.
func WithProjectName(name string) Option {
	return func(c *config) {
		if name != "" {
			c.projectName = name
		}
	}
}

// WithMigrationDir 设置迁移文件目录（默认 "database/migrations"）.
func WithMigrationDir(dir string) Option {
	return func(c *config) {
		if dir != "" {
			c.migrationDir = filepath.Clean(dir)
		}
	}
}

// WithModelDir 设置 model 生成目录（默认 "internal/models"）.
func WithModelDir(dir string) Option {
	return func(c *config) {
		if dir != "" {
			c.modelDir = filepath.Clean(dir)
		}
	}
}

// WithRepositoryDir 设置 repository 生成目录（默认 "internal/repository"）.
func WithRepositoryDir(dir string) Option {
	return func(c *config) {
		if dir != "" {
			c.repositoryDir = filepath.Clean(dir)
		}
	}
}

// WithDDLDir 设置 DDL 输出目录（默认 "database/ddl"）.
func WithDDLDir(dir string) Option {
	return func(c *config) {
		if dir != "" {
			c.ddlDir = filepath.Clean(dir)
		}
	}
}

// WithTimeout 设置迁移操作超时（默认 5 分钟）.
// 超时同时决定 MySQL advisory lock 的最长等待时间.
func WithTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithLogger 设置结构化日志实现.
// 传入 nil 时使用默认的 stdout 日志；生产环境推荐注入 zerolog/zap 等实现.
func WithLogger(l migration.Logger) Option {
	return func(c *config) {
		if l != nil {
			c.logger = l
		}
	}
}

// WithDDLModels 注册可用于 make ddl 的 GORM 模型.
func WithDDLModels(models ...any) Option {
	return func(c *config) {
		c.ddlModels = append(c.ddlModels, models...)
	}
}

// defaultConfig 返回默认配置.
func defaultConfig() *config {
	return &config{
		projectName:    "project_name",
		migrationDir:   "database/migrations",
		modelDir:       "internal/models",
		repositoryDir:  "internal/repository",
		ddlDir:         "database/ddl",
		timeout:        5 * time.Minute,
		logger:         migration.DefaultLogger(),
		providerOpener: newGooseProvider,
		versionReader:  appliedVersions,
	}
}

// NewCommands 构建迁移与代码生成命令树.
// db 为 nil 时返回 migration.ErrInvalidArgument；opts 中的 nil Option 被忽略；
// 迁移执行引擎当前仅支持 MySQL，其他方言返回 migration.ErrUnsupportedDatabase.
// 每次调用返回独立的命令树，同一进程内多次调用互不影响.
//
// 并发安全：读类命令（status/pretend/lint）只读——不获取迁移锁、不创建版本表、
// 无任何数据库写入，可与迁移并行执行；写类命令（up/down/down-to/reset/fresh）
// 之间由 MySQL advisory lock 互斥（fresh 从删表起全程持锁），且执行前会对迁移目录
// 强制静态 lint，存在 error 级问题（如 empty_up/empty_down 半成品）时拒绝触碰数据库.
func NewCommands(db *gorm.DB, opts ...Option) (*Commands, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database connection is required", migration.ErrInvalidArgument)
	}
	if name := db.Name(); name != "mysql" {
		return nil, fmt.Errorf("%w: dialect %q (the migration engine currently supports mysql only)", migration.ErrUnsupportedDatabase, name)
	}

	cfg := defaultConfig()
	cfg.db = db
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(cfg)
	}

	return &Commands{
		Migrate: newMigrateCommand(cfg),
		Make: make.NewCommand(make.Config{
			ProjectName:   cfg.projectName,
			ModelDir:      cfg.modelDir,
			RepositoryDir: cfg.repositoryDir,
			MigrationDir:  cfg.migrationDir,
			DDLDir:        cfg.ddlDir,
			DB:            cfg.db,
			DDLModels:     cfg.ddlModels,
		}),
	}, nil
}

// newContext 创建带超时的 context.
func newContext(cfg *config) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), cfg.timeout)
}

// newMigrateCommand 构建 migrate 命令树.
func newMigrateCommand(cfg *config) *cobra.Command {
	root := &cobra.Command{
		Use:   "migrate",
		Short: "Run database migration",
	}

	up := &cobra.Command{
		Use:   "up",
		Short: "Apply all pending migrations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUp(cmd, cfg)
		},
	}

	down := &cobra.Command{
		Use:   "down",
		Short: "Roll back the most recently applied migration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDown(cmd, cfg)
		},
	}

	downTo := &cobra.Command{
		Use:   "down-to <version>",
		Short: "Roll back migrations down to (but not including) the given version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDownTo(cmd, cfg, args[0])
		},
	}

	reset := &cobra.Command{
		Use:   "reset",
		Short: "Roll back all applied migrations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReset(cmd, cfg)
		},
	}

	status := &cobra.Command{
		Use:   "status",
		Short: "Show current version and Applied/Pending state of each migration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runStatus(cmd, cfg)
		},
	}

	pretend := &cobra.Command{
		Use:   "pretend",
		Short: "Print pending migration files and their Up SQL without executing them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPretend(cmd, cfg)
		},
	}

	fresh := &cobra.Command{
		Use:   "fresh",
		Short: "Drop all tables and re-run all migrations (requires --force)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runFresh(cmd, cfg)
		},
	}
	fresh.Flags().Bool("force", false, "Required to actually drop all tables; without it fresh refuses to run")

	lint := &cobra.Command{
		Use:   "lint",
		Short: "Statically lint migration files (no database connection required)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runLint(cmd, cfg)
		},
	}
	lint.Flags().Bool("strict", false, "Fail on warnings as well as errors")

	root.AddCommand(up, down, downTo, reset, status, pretend, fresh, lint)
	return root
}

// lintBeforeWrite 在写类命令触碰数据库前强制执行静态 lint.
// goose 对空 Up/Down 迁移按成功处理并照常写/删版本记录，
// 执行前的静态检查是唯一能拦截半成品迁移、避免版本状态漂移的防线.
func lintBeforeWrite(cfg *config) error {
	report, err := migration.Lint(cfg.migrationDir)
	if err != nil {
		return fmt.Errorf("pre-run lint: %w", err)
	}
	if !report.HasErrors() {
		return nil
	}
	var b strings.Builder
	for _, issue := range report.Issues {
		if issue.Severity != migration.LintSeverityError {
			continue
		}
		fmt.Fprintf(&b, "\n  [%s] %s: %s", issue.Code, issue.Name, issue.Message)
	}
	return fmt.Errorf("%w: refusing to touch the database with %d lint error(s):%s",
		migration.ErrLintFailed, report.ErrorCount(), b.String())
}

func runUp(cmd *cobra.Command, cfg *config) error {
	ctx, cancel := newContext(cfg)
	defer cancel()

	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}
	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	if len(results) == 0 {
		cmd.Println("Database is up to date.")
		return nil
	}

	printResults(cmd, results)
	cmd.Printf("Migrations completed (%d applied).\n", len(results))
	return nil
}

func runDown(cmd *cobra.Command, cfg *config) error {
	ctx, cancel := newContext(cfg)
	defer cancel()

	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}
	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	result, err := provider.Down(ctx)
	if err != nil {
		if isNothingToRollback(err) {
			cmd.Println("Nothing to roll back.")
			return nil
		}
		return fmt.Errorf("migrate down: %w", err)
	}

	printResults(cmd, []*goose.MigrationResult{result})
	cmd.Println("Rollback completed.")
	return nil
}

func runDownTo(cmd *cobra.Command, cfg *config, rawVersion string) error {
	version, err := strconv.ParseInt(rawVersion, 10, 64)
	if err != nil || version < 0 {
		return fmt.Errorf("%w: version must be a non-negative integer, got %q", migration.ErrInvalidArgument, rawVersion)
	}

	ctx, cancel := newContext(cfg)
	defer cancel()

	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}
	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	results, err := provider.DownTo(ctx, version)
	if err != nil {
		return fmt.Errorf("migrate down-to %d: %w", version, err)
	}
	if len(results) == 0 {
		cmd.Println("Nothing to roll back.")
		return nil
	}

	printResults(cmd, results)
	cmd.Printf("Rolled back %d migration(s).\n", len(results))
	return nil
}

func runReset(cmd *cobra.Command, cfg *config) error {
	ctx, cancel := newContext(cfg)
	defer cancel()

	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}
	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	results, err := provider.DownTo(ctx, 0)
	if err != nil {
		return fmt.Errorf("migrate reset: %w", err)
	}
	if len(results) == 0 {
		cmd.Println("Nothing to roll back.")
		return nil
	}

	printResults(cmd, results)
	cmd.Printf("Reset completed (%d rolled back).\n", len(results))
	return nil
}

func runStatus(cmd *cobra.Command, cfg *config) error {
	ctx, cancel := newContext(cfg)
	defer cancel()

	// Provider 仅用于 ListSources（纯文件收集）；构造与调用均不触碰数据库.
	// 不能走 provider.Status/GetDBVersion：goose v3 的这两个方法会获取
	// SessionLock 并确保创建版本表，读类命令必须保持真正只读.
	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	applied, err := cfg.versionReader(ctx, cfg)
	if err != nil {
		return fmt.Errorf("migrate status: %w", err)
	}

	var version int64
	for v := range applied {
		version = max(version, v)
	}
	cmd.Printf("Current version: %d\n\n", version)

	sources := provider.ListSources()
	if len(sources) == 0 {
		cmd.Println("No migrations found.")
		return nil
	}

	cmd.Printf("%-60s %-10s %s\n", "Migration", "Status", "Applied At")
	cmd.Println(strings.Repeat("-", 100))
	// 注意：本文件 import 的 make 包遮蔽了内建 make，这里用字面量初始化.
	known := map[int64]struct{}{}
	for _, source := range sources {
		known[source.Version] = struct{}{}
		state, appliedAt := goose.StatePending, "-"
		if t, ok := applied[source.Version]; ok {
			state = goose.StateApplied
			appliedAt = t.Format(time.DateTime)
		}
		cmd.Printf("%-60s %-10s %s\n", filepath.Base(source.Path), string(state), appliedAt)
	}

	// 孤儿版本：版本表中存在但源文件缺失（goose Status 仅遍历源文件的盲区）.
	for _, v := range slices.Sorted(maps.Keys(applied)) {
		if _, ok := known[v]; !ok {
			cmd.Printf("\n[WARN] orphan version %d: applied in database but no source file exists in %s\n", v, cfg.migrationDir)
		}
	}
	return nil
}

// appliedVersions 只读地返回版本表中已应用的版本及其应用时间.
// 版本表不存在时返回 nil（调用方视为全部 pending、当前版本 0）——
// 读类命令不创建版本表、不获取迁移锁、不产生任何写入.
// version 0 是 goose 初始化版本表时插入的哨兵行，不参与比对.
func appliedVersions(ctx context.Context, cfg *config) (map[int64]time.Time, error) {
	var count int64
	err := cfg.db.WithContext(ctx).
		Table("information_schema.tables").
		Where("table_schema = ? AND table_name = ?", migration.CurrentDatabase(cfg.db), goose.DefaultTablename).
		Count(&count).Error
	if err != nil {
		return nil, fmt.Errorf("check version table existence: %w", err)
	}
	if count == 0 {
		return nil, nil
	}

	var rows []struct {
		VersionID int64
		Tstamp    sql.NullTime
	}
	err = cfg.db.WithContext(ctx).
		Table(goose.DefaultTablename).
		Where("version_id > 0").
		Order("version_id").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("read version table: %w", err)
	}

	// 注意：本文件 import 的 make 包遮蔽了内建 make，这里用字面量初始化.
	applied := map[int64]time.Time{}
	for _, row := range rows {
		applied[row.VersionID] = row.Tstamp.Time
	}
	return applied, nil
}

func runPretend(cmd *cobra.Command, cfg *config) (retErr error) {
	ctx, cancel := newContext(cfg)
	defer cancel()

	// 与 runStatus 相同：只读路径，不走会加锁建表的 provider.Status.
	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	applied, err := cfg.versionReader(ctx, cfg)
	if err != nil {
		return fmt.Errorf("migrate pretend: %w", err)
	}
	var root *os.Root
	defer func() {
		if root == nil {
			return
		}
		if closeErr := root.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close migration dir %s: %w", cfg.migrationDir, closeErr)
		}
	}()

	pending := 0
	for _, source := range provider.ListSources() {
		if _, ok := applied[source.Version]; ok {
			continue
		}
		pending++
		if root == nil {
			root, err = os.OpenRoot(cfg.migrationDir)
			if err != nil {
				return fmt.Errorf("open migration dir %s: %w", cfg.migrationDir, err)
			}
		}

		name := filepath.Base(source.Path)
		content, readErr := root.ReadFile(name)
		if readErr != nil {
			return fmt.Errorf("read migration file %s: %w", name, readErr)
		}

		cmd.Printf("-- %s\n%s\n\n", name, upSection(string(content)))
	}

	if pending == 0 {
		cmd.Println("No pending migrations. Database is up to date.")
		return nil
	}
	cmd.Printf("%d pending migration(s). Run 'migrate up' to execute them (execution still enforces lint checks and version ordering).\n", pending)
	return nil
}

// upSection 截取迁移文件的 Up 段内容；文件无注解时原样返回（lint 负责报告）.
func upSection(content string) string {
	const upMarker, downMarker = "-- +goose Up", "-- +goose Down"
	if idx := strings.Index(content, upMarker); idx >= 0 {
		content = content[idx+len(upMarker):]
	}
	if idx := strings.Index(content, downMarker); idx >= 0 {
		content = content[:idx]
	}
	return strings.TrimSpace(content)
}

func runFresh(cmd *cobra.Command, cfg *config) (retErr error) {
	ctx, cancel := newContext(cfg)
	defer cancel()

	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		return err
	}
	dbname := migration.CurrentDatabase(cfg.db)
	if !force {
		return fmt.Errorf(
			"%w: fresh would DROP ALL TABLES in database %q; re-run with --force to confirm",
			migration.ErrInvalidArgument, dbname,
		)
	}

	// 静态 lint 在触碰数据库前完成：半成品迁移必须在删表之前拦截.
	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}

	// 全程互斥：获取与其他写类命令相同的 advisory lock 并持有至重建完成，
	// 保证"删表 → Up"不与任何并发迁移交错.
	sqlDB, err := cfg.db.DB()
	if err != nil {
		return fmt.Errorf("get *sql.DB from gorm: %w", err)
	}
	// 持锁连接之外，删表与迁移还需要至少一条连接；池上限为 1 时会死等到超时，快速拒绝.
	if sqlDB.Stats().MaxOpenConnections == 1 {
		return fmt.Errorf(
			"%w: fresh needs at least 2 connections (one holds the migration lock while dropping and re-applying); increase SetMaxOpenConns",
			migration.ErrInvalidArgument,
		)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection for migration lock: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("release lock connection: %w", closeErr)
		}
	}()

	locker := newMySQLSessionLocker(dbname, goose.DefaultTablename, cfg.logger)
	if err := locker.SessionLock(ctx, conn); err != nil {
		return err
	}
	// ctx 超时/取消后仍须释放锁，与 goose Provider 的清理语义一致.
	defer func() {
		if unlockErr := locker.SessionUnlock(context.WithoutCancel(ctx), conn); unlockErr != nil && retErr == nil {
			retErr = unlockErr
		}
	}()

	cfg.logger.Warn("dropping all tables", "database", dbname)
	if err := migration.DeleteAllTables(ctx, cfg.db); err != nil {
		return fmt.Errorf("delete all tables: %w", err)
	}
	cfg.logger.Info("all tables dropped", "database", dbname)

	// 版本表已被删除，必须构建新 Provider（goose 的版本表创建受实例级 sync.Once 守卫）；
	// 本命令已持有迁移锁，Provider 不再注入 SessionLocker，避免跨连接重复获取死锁.
	provider, err := cfg.providerOpener(cfg, false)
	if err != nil {
		return err
	}

	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate fresh: %w", err)
	}

	printResults(cmd, results)
	cmd.Printf("Fresh migration completed (%d applied).\n", len(results))
	return nil
}

func runLint(cmd *cobra.Command, cfg *config) error {
	strict, err := cmd.Flags().GetBool("strict")
	if err != nil {
		return err
	}

	report, err := migration.Lint(cfg.migrationDir)
	if err != nil {
		return fmt.Errorf("migrate lint: %w", err)
	}

	if len(report.Issues) == 0 {
		cmd.Println("Migration lint passed. No issues found.")
		return nil
	}

	for _, issue := range report.Issues {
		cmd.Printf("[%s] %s: %s (%s)\n",
			strings.ToUpper(string(issue.Severity)),
			issue.Name,
			issue.Message,
			issue.Code,
		)
	}

	cmd.Printf("\nSummary: %d error(s), %d warning(s)\n", report.ErrorCount(), report.WarningCount())

	if report.HasErrors() || (strict && report.HasWarnings()) {
		return fmt.Errorf("%w: %d error(s), %d warning(s)", migration.ErrLintFailed, report.ErrorCount(), report.WarningCount())
	}
	return nil
}

// printResults 输出迁移执行结果.
func printResults(cmd *cobra.Command, results []*goose.MigrationResult) {
	for _, r := range results {
		cmd.Printf("%s %s (%s)\n", r.Direction, filepath.Base(r.Source.Path), r.Duration.Round(time.Millisecond))
	}
}

// isNothingToRollback 判断错误是否表示没有可回滚的迁移.
func isNothingToRollback(err error) bool {
	return errors.Is(err, goose.ErrNoCurrentVersion) || errors.Is(err, goose.ErrNoNextVersion)
}
