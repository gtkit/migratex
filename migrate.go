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
// Migrate 对应 `migrate` 命令（up/down/down-to/reset/refresh/mark-applied/status/pretend/fresh/lint），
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
	cmdDir         string
	timeout        time.Duration
	logger         migration.Logger
	ddlModels      []any
	providerOpener providerOpener
	versionReader  versionReader
	optionErr      error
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
// 非法输入会使 NewCommands 返回 migration.ErrInvalidArgument.
type Option func(*config)

func (c *config) rejectOption(reason string) {
	if c.optionErr == nil {
		c.optionErr = fmt.Errorf("%w: %s", migration.ErrInvalidArgument, reason)
	}
}

// WithProjectName 设置项目名称（module path），用于代码生成的 import 路径.
func WithProjectName(name string) Option {
	return func(c *config) {
		if name == "" {
			c.rejectOption("project name must not be empty")
			return
		}
		c.projectName = name
	}
}

// WithMigrationDir 设置迁移文件目录（默认 "database/migrations"）.
func WithMigrationDir(dir string) Option {
	return func(c *config) {
		if dir == "" {
			c.rejectOption("migration directory must not be empty")
			return
		}
		c.migrationDir = filepath.Clean(dir)
	}
}

// WithModelDir 设置 model 生成目录（默认 "internal/models"）.
func WithModelDir(dir string) Option {
	return func(c *config) {
		if dir == "" {
			c.rejectOption("model directory must not be empty")
			return
		}
		c.modelDir = filepath.Clean(dir)
	}
}

// WithRepositoryDir 设置 repository 生成目录（默认 "internal/repository"）.
func WithRepositoryDir(dir string) Option {
	return func(c *config) {
		if dir == "" {
			c.rejectOption("repository directory must not be empty")
			return
		}
		c.repositoryDir = filepath.Clean(dir)
	}
}

// WithDDLDir 设置 DDL 输出目录（默认 "database/ddl"）.
func WithDDLDir(dir string) Option {
	return func(c *config) {
		if dir == "" {
			c.rejectOption("DDL directory must not be empty")
			return
		}
		c.ddlDir = filepath.Clean(dir)
	}
}

// WithCmdDir 设置 make cmd 生成目录（默认 "cmd"）.
func WithCmdDir(dir string) Option {
	return func(c *config) {
		if dir == "" {
			c.rejectOption("command directory must not be empty")
			return
		}
		c.cmdDir = filepath.Clean(dir)
	}
}

// WithTimeout 设置迁移操作超时（默认 5 分钟）.
// 超时同时决定 MySQL advisory lock 的最长等待时间.
func WithTimeout(d time.Duration) Option {
	return func(c *config) {
		if d <= 0 {
			c.rejectOption("timeout must be positive")
			return
		}
		c.timeout = d
	}
}

// WithLogger 设置结构化日志实现.
// 传入 nil 会使 NewCommands 返回 migration.ErrInvalidArgument；生产环境推荐注入 zerolog/zap 等实现.
func WithLogger(l migration.Logger) Option {
	return func(c *config) {
		if l == nil {
			c.rejectOption("logger must not be nil")
			return
		}
		c.logger = l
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
		cmdDir:         "cmd",
		timeout:        5 * time.Minute,
		logger:         migration.DefaultLogger(),
		providerOpener: newGooseProvider,
		versionReader:  appliedVersions,
	}
}

// NewCommands 构建迁移与代码生成命令树.
// db 为 nil 或 Option 输入非法时返回 migration.ErrInvalidArgument；opts 中的 nil Option 被忽略；
// 迁移执行引擎当前仅支持 MySQL，其他方言返回 migration.ErrUnsupportedDatabase.
// 每次调用返回独立的命令树，同一进程内多次调用互不影响.
//
// 并发安全：读类命令（status/pretend/lint）只读——不获取迁移锁、不创建版本表、
// 无任何数据库写入，可与迁移并行执行；写类命令（up/down/down-to/reset/refresh/mark-applied/fresh）
// 之间由 MySQL advisory lock 互斥（fresh 从删表起、refresh 从回滚起、mark-applied 写版本表期间全程持锁），
// 且执行前会对迁移目录强制静态 lint，存在 error 级问题（如 empty_up/empty_down 半成品）时拒绝触碰数据库.
// mark-applied 只写 goose 版本表、不执行迁移 SQL，用于 baseline 已存在等价 schema 的存量库.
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
		if cfg.optionErr != nil {
			return nil, cfg.optionErr
		}
	}

	return &Commands{
		Migrate: newMigrateCommand(cfg),
		Make: make.NewCommand(make.Config{
			ProjectName:   cfg.projectName,
			ModelDir:      cfg.modelDir,
			RepositoryDir: cfg.repositoryDir,
			MigrationDir:  cfg.migrationDir,
			DDLDir:        cfg.ddlDir,
			CmdDir:        cfg.cmdDir,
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
		Short: "Roll back applied migrations (requires --force; default the most recent one; --step rolls back at most N)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDown(cmd, cfg)
		},
	}
	down.Flags().Int("step", 1, "Roll back at most N applied migrations (must be >= 1); fewer applied is not an error")
	down.Flags().Bool("force", false, "Required to roll back migrations; without it down refuses to run")

	downTo := &cobra.Command{
		Use:   "down-to <version>",
		Short: "Roll back migrations down to (but not including) the given version (requires --force)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDownTo(cmd, cfg, args[0])
		},
	}
	downTo.Flags().Bool("force", false, "Required to roll back migrations; without it down-to refuses to run")

	reset := &cobra.Command{
		Use:   "reset",
		Short: "Roll back all applied migrations (requires --force)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReset(cmd, cfg)
		},
	}
	reset.Flags().Bool("force", false, "Required to roll back all migrations; without it reset refuses to run")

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

	refresh := &cobra.Command{
		Use:   "refresh",
		Short: "Roll back all migrations then re-apply them in one lock (requires --force; runs every Down; may drop columns/tables and data)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRefresh(cmd, cfg)
		},
	}
	refresh.Flags().Bool("force", false, "Required to rebuild migrations; without it refresh refuses to run")

	markApplied := &cobra.Command{
		Use:   "mark-applied",
		Short: "Mark pending migrations as applied WITHOUT running their SQL (baseline an existing database)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMarkApplied(cmd, cfg)
		},
	}
	markApplied.Flags().Bool("force", false, "Required to record versions without executing SQL; without it mark-applied refuses to run")
	markApplied.Flags().String("to", "", "Only mark pending versions <= this version as applied (default: all pending)")

	lint := &cobra.Command{
		Use:   "lint",
		Short: "Statically lint migration files (no database connection required)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runLint(cmd, cfg)
		},
	}
	lint.Flags().Bool("strict", false, "Fail on warnings as well as errors")

	root.AddCommand(up, down, downTo, reset, refresh, markApplied, status, pretend, fresh, lint)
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
	step, err := cmd.Flags().GetInt("step")
	if err != nil {
		return err
	}
	if step < 1 {
		return fmt.Errorf("%w: --step must be a positive integer, got %d", migration.ErrInvalidArgument, step)
	}
	if err := requireForce(cmd, "down"); err != nil {
		return err
	}

	ctx, cancel := newContext(cfg)
	defer cancel()

	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}

	// step==1：单条回滚，goose 在该次 Down 内自持锁即保证原子，1 条连接足够，保持默认行为.
	if step == 1 {
		provider, err := openProvider(cfg)
		if err != nil {
			return err
		}
		results, err := rollbackAtMost(ctx, provider, 1)
		if err != nil {
			return err
		}
		return reportRollback(cmd, results)
	}

	// step>1：多条回滚必须原子且与其他写命令互斥——外层一次性持锁，锁内用未注入锁的
	// Provider 循环，避免每次 Down 各自加解锁导致锁在两步之间被释放、被并发迁移交错.
	sqlDB, err := cfg.db.DB()
	if err != nil {
		return fmt.Errorf("get *sql.DB from gorm: %w", err)
	}
	if sqlDB.Stats().MaxOpenConnections == 1 {
		return fmt.Errorf(
			"%w: down --step > 1 needs at least 2 connections (one holds the migration lock while rolling back); increase SetMaxOpenConns",
			migration.ErrInvalidArgument,
		)
	}

	return withMigrationLock(ctx, cfg, func(_ *sql.Conn) error {
		provider, err := cfg.providerOpener(cfg, false)
		if err != nil {
			return err
		}
		results, err := rollbackAtMost(ctx, provider, step)
		if err != nil {
			return err
		}
		return reportRollback(cmd, results)
	})
}

// rollbackAtMost 最多回滚 n 条：逐条 Down，命中"无可回滚"即停并返回实际结果.
func rollbackAtMost(ctx context.Context, provider migrationProvider, n int) ([]*goose.MigrationResult, error) {
	// 本文件 import 的 make 包遮蔽了内建 make，用 var + append.
	var results []*goose.MigrationResult
	for range n {
		result, err := provider.Down(ctx)
		if err != nil {
			if isNothingToRollback(err) {
				break
			}
			return nil, fmt.Errorf("migrate down: %w", err)
		}
		results = append(results, result)
	}
	return results, nil
}

// reportRollback 统一输出回滚结果：无可回滚给成功提示，否则打印各条并汇总实际数量.
func reportRollback(cmd *cobra.Command, results []*goose.MigrationResult) error {
	if len(results) == 0 {
		cmd.Println("Nothing to roll back.")
		return nil
	}
	printResults(cmd, results)
	cmd.Printf("Rolled back %d migration(s).\n", len(results))
	return nil
}

func runDownTo(cmd *cobra.Command, cfg *config, rawVersion string) error {
	version, err := strconv.ParseInt(rawVersion, 10, 64)
	if err != nil || version < 0 {
		return fmt.Errorf("%w: version must be a non-negative integer, got %q", migration.ErrInvalidArgument, rawVersion)
	}
	if err := requireForce(cmd, "down-to"); err != nil {
		return err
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
	if err := requireForce(cmd, "reset"); err != nil {
		return err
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
		unlockCtx, cancel := newLockReleaseContext(ctx)
		defer cancel()
		if unlockErr := locker.SessionUnlock(unlockCtx, conn); unlockErr != nil && retErr == nil {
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

func runRefresh(cmd *cobra.Command, cfg *config) error {
	if err := requireForce(cmd, "refresh"); err != nil {
		return err
	}

	ctx, cancel := newContext(cfg)
	defer cancel()

	// 静态 lint 在触碰数据库前完成：半成品迁移必须在回滚之前拦截.
	if err := lintBeforeWrite(cfg); err != nil {
		return err
	}

	// 与 fresh 相同：持锁连接之外，DownTo/Up 还需至少一条连接；池上限为 1 时会死等到超时，快速拒绝.
	sqlDB, err := cfg.db.DB()
	if err != nil {
		return fmt.Errorf("get *sql.DB from gorm: %w", err)
	}
	if sqlDB.Stats().MaxOpenConnections == 1 {
		return fmt.Errorf(
			"%w: refresh needs at least 2 connections (one holds the migration lock while rolling back and re-applying); increase SetMaxOpenConns",
			migration.ErrInvalidArgument,
		)
	}

	return withMigrationLock(ctx, cfg, func(_ *sql.Conn) error {
		// 已手工持锁：Provider 不再注入 SessionLocker，避免跨连接重复获取同名锁死锁.
		provider, err := cfg.providerOpener(cfg, false)
		if err != nil {
			return err
		}
		downResults, err := provider.DownTo(ctx, 0)
		if err != nil {
			return fmt.Errorf("migrate refresh (rollback): %w", err)
		}
		upResults, err := provider.Up(ctx)
		if err != nil {
			return fmt.Errorf("migrate refresh (apply): %w", err)
		}

		printResults(cmd, downResults)
		printResults(cmd, upResults)
		cmd.Printf("Refresh completed (%d rolled back, %d applied).\n", len(downResults), len(upResults))
		return nil
	})
}

func runMarkApplied(cmd *cobra.Command, cfg *config) error {
	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		return err
	}
	if !force {
		return fmt.Errorf(
			"%w: mark-applied records versions without executing their SQL and can hide schema drift; re-run with --force to confirm",
			migration.ErrInvalidArgument,
		)
	}

	rawTo, err := cmd.Flags().GetString("to")
	if err != nil {
		return err
	}
	rawTo = strings.TrimSpace(rawTo)
	hasTo := rawTo != ""
	var toVersion int64
	if hasTo {
		toVersion, err = strconv.ParseInt(rawTo, 10, 64)
		if err != nil || toVersion <= 0 {
			return fmt.Errorf("%w: --to must be a positive integer version, got %q", migration.ErrInvalidArgument, rawTo)
		}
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
	sources := provider.ListSources()

	// 读取已应用集合、计算待标记版本、写入版本表——全部在同一把迁移锁内完成，
	// 避免"锁外算快照、锁内写入"之间被并发 up/down 改变已应用集合的竞态.
	marked := 0
	lockErr := withMigrationLock(ctx, cfg, func(conn *sql.Conn) error {
		if err := ensureVersionTable(ctx, conn); err != nil {
			return err
		}
		applied, err := appliedVersionsOnConn(ctx, conn)
		if err != nil {
			return err
		}
		versions := versionsToMark(sources, applied, toVersion, hasTo)
		if len(versions) == 0 {
			cmd.Println("No pending migrations to mark as applied.")
			return nil
		}
		cmd.Println("Marking the following migration version(s) as applied WITHOUT running their SQL:")
		for _, v := range versions {
			cmd.Printf("  %d\n", v)
		}
		if err := insertAppliedVersions(ctx, conn, versions); err != nil {
			return err
		}
		marked = len(versions)
		return nil
	})
	if lockErr != nil {
		return fmt.Errorf("migrate mark-applied: %w", lockErr)
	}
	if marked > 0 {
		cmd.Printf("Marked %d migration(s) as applied.\n", marked)
	}
	return nil
}

// versionsToMark 计算待标记为已应用的版本：源文件中版本号为正、当前处于 pending
// （不在 applied 集合）、且给定 --to 时不超过上界的版本，按升序返回.
func versionsToMark(sources []*goose.Source, applied map[int64]time.Time, toVersion int64, hasTo bool) []int64 {
	// 本文件 import 的 make 包遮蔽了内建 make，用 var + append.
	var versions []int64
	for _, source := range sources {
		if source.Version <= 0 {
			continue
		}
		if _, ok := applied[source.Version]; ok {
			continue
		}
		if hasTo && source.Version > toVersion {
			continue
		}
		versions = append(versions, source.Version)
	}
	slices.Sort(versions)
	return versions
}

// ensureVersionTable 在持锁连接上创建 goose 版本表（若不存在）. 建表 DDL 对齐 goose MySQL
// 方言（github.com/pressly/goose/v3 internal/dialects/mysql.go），使 status/up 能识别记录.
// 不写入 goose 的 version 0 哨兵行：该行仅在 TableExists 探测不受支持时作为存在性回退，
// 而 MySQL 方言支持 TableExists，goose 永不读它；migratex 的版本读取亦恒过滤 version_id > 0.
func ensureVersionTable(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, ensureGooseVersionTableSQL); err != nil {
		return fmt.Errorf("ensure version table: %w", err)
	}
	return nil
}

// insertAppliedVersions 在持锁连接上以单个事务幂等写入 is_applied 记录，全成或全败——
// 任一条失败则整体回滚，不留部分 baseline. 已存在的 version_id 由 NOT EXISTS 跳过.
func insertAppliedVersions(ctx context.Context, conn *sql.Conn, versions []int64) (retErr error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin mark-applied transaction: %w", err)
	}
	defer func() {
		if retErr != nil {
			if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
				retErr = fmt.Errorf("%w; rollback failed: %w", retErr, rbErr)
			}
		}
	}()

	for _, v := range versions {
		if _, err := tx.ExecContext(ctx, insertAppliedVersionSQL, v, v); err != nil {
			return fmt.Errorf("mark version %d applied: %w", v, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit mark-applied transaction: %w", err)
	}
	return nil
}

const (
	gooseVersionTableName = goose.DefaultTablename

	ensureGooseVersionTableSQL = "CREATE TABLE IF NOT EXISTS `" + gooseVersionTableName + "` (" +
		"id bigint(20) unsigned NOT NULL AUTO_INCREMENT, " +
		"version_id bigint NOT NULL, " +
		"is_applied boolean NOT NULL, " +
		"tstamp timestamp NULL default now(), " +
		"PRIMARY KEY(id))"
	readAppliedVersionsSQL  = "SELECT version_id, tstamp FROM `" + gooseVersionTableName + "` WHERE version_id > 0 ORDER BY version_id"
	insertAppliedVersionSQL = "INSERT INTO `" + gooseVersionTableName + "` (version_id, is_applied) SELECT ?, TRUE FROM DUAL " +
		"WHERE NOT EXISTS (SELECT 1 FROM `" + gooseVersionTableName + "` WHERE version_id = ?)"
)

func appliedVersionsOnConn(ctx context.Context, conn *sql.Conn) (applied map[int64]time.Time, retErr error) {
	rows, err := conn.QueryContext(ctx, readAppliedVersionsSQL)
	if err != nil {
		return nil, fmt.Errorf("read version table: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close version rows: %w", closeErr)
		}
	}()

	applied = map[int64]time.Time{}
	for rows.Next() {
		var versionID int64
		var appliedAt sql.NullTime
		if err := rows.Scan(&versionID, &appliedAt); err != nil {
			return nil, fmt.Errorf("scan version row: %w", err)
		}
		applied[versionID] = appliedAt.Time
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate version rows: %w", err)
	}
	return applied, nil
}

// withMigrationLock 获取写类命令共享的 MySQL advisory lock，在持锁连接上运行 fn，
// 并保证释放锁与归还连接；ctx 被取消后仍用有界清理 context 释放锁.
func withMigrationLock(ctx context.Context, cfg *config, fn func(lockConn *sql.Conn) error) (retErr error) {
	sqlDB, err := cfg.db.DB()
	if err != nil {
		return fmt.Errorf("get *sql.DB from gorm: %w", err)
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

	locker := newMySQLSessionLocker(migration.CurrentDatabase(cfg.db), goose.DefaultTablename, cfg.logger)
	if err := locker.SessionLock(ctx, conn); err != nil {
		return err
	}
	defer func() {
		unlockCtx, cancel := newLockReleaseContext(ctx)
		defer cancel()
		if unlockErr := locker.SessionUnlock(unlockCtx, conn); unlockErr != nil && retErr == nil {
			retErr = unlockErr
		}
	}()

	return fn(conn)
}

func requireForce(cmd *cobra.Command, operation string) error {
	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		return err
	}
	if !force {
		return fmt.Errorf(
			"%w: %s can roll back schema or data; re-run with --force to confirm",
			migration.ErrInvalidArgument,
			operation,
		)
	}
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
