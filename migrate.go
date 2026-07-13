package migrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	projectName   string
	db            *gorm.DB
	migrationDir  string
	modelDir      string
	repositoryDir string
	ddlDir        string
	timeout       time.Duration
	logger        migration.Logger
	ddlModels     []any
}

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
		projectName:   "project_name",
		migrationDir:  "database/migrations",
		modelDir:      "internal/models",
		repositoryDir: "internal/repository",
		ddlDir:        "database/ddl",
		timeout:       5 * time.Minute,
		logger:        migration.DefaultLogger(),
	}
}

// NewCommands 构建迁移与代码生成命令树.
// db 为 nil 时返回 migration.ErrInvalidArgument；
// 迁移执行引擎当前仅支持 MySQL，其他方言返回 migration.ErrUnsupportedDatabase.
// 每次调用返回独立的命令树，同一进程内多次调用互不影响.
//
// 并发安全：读类命令（status/pretend/lint）不获取迁移锁，可与迁移并行执行；
// 写类命令（up/down/down-to/reset/fresh）之间由 MySQL advisory lock 互斥.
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

func runUp(cmd *cobra.Command, cfg *config) error {
	ctx, cancel := newContext(cfg)
	defer cancel()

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

	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	statuses, err := provider.Status(ctx)
	if err != nil {
		return fmt.Errorf("migrate status: %w", err)
	}

	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("get database version: %w", err)
	}
	cmd.Printf("Current version: %d\n\n", version)

	if len(statuses) == 0 {
		cmd.Println("No migrations found.")
		return nil
	}

	cmd.Printf("%-60s %-10s %s\n", "Migration", "Status", "Applied At")
	cmd.Println(strings.Repeat("-", 100))
	for _, s := range statuses {
		appliedAt := "-"
		if s.State == goose.StateApplied {
			appliedAt = s.AppliedAt.Format(time.DateTime)
		}
		cmd.Printf("%-60s %-10s %s\n", filepath.Base(s.Source.Path), string(s.State), appliedAt)
	}

	orphans, err := orphanVersions(ctx, cfg, provider)
	if err != nil {
		return fmt.Errorf("check orphan versions: %w", err)
	}
	for _, v := range orphans {
		cmd.Printf("\n[WARN] orphan version %d: applied in database but no source file exists in %s\n", v, cfg.migrationDir)
	}
	return nil
}

// orphanVersions 返回版本表中存在但源文件缺失的版本（goose Status 的盲区）.
// version 0 是 goose 初始化版本表时插入的哨兵行，不参与比对.
func orphanVersions(ctx context.Context, cfg *config, provider *goose.Provider) ([]int64, error) {
	// 注意：本文件 import 的 make 包遮蔽了内建 make，这里用字面量初始化.
	known := map[int64]struct{}{}
	for _, source := range provider.ListSources() {
		known[source.Version] = struct{}{}
	}

	var applied []int64
	err := cfg.db.WithContext(ctx).
		Table(goose.DefaultTablename).
		Where("version_id > 0").
		Order("version_id").
		Pluck("version_id", &applied).Error
	if err != nil {
		return nil, err
	}

	var orphans []int64
	for _, v := range applied {
		if _, ok := known[v]; !ok {
			orphans = append(orphans, v)
		}
	}
	return orphans, nil
}

func runPretend(cmd *cobra.Command, cfg *config) error {
	ctx, cancel := newContext(cfg)
	defer cancel()

	provider, err := openProvider(cfg)
	if err != nil {
		return err
	}

	statuses, err := provider.Status(ctx)
	if err != nil {
		return fmt.Errorf("migrate pretend: %w", err)
	}

	pending := 0
	for _, s := range statuses {
		if s.State != goose.StatePending {
			continue
		}
		pending++

		name := filepath.Base(s.Source.Path)
		content, readErr := os.ReadFile(filepath.Join(cfg.migrationDir, name))
		if readErr != nil {
			return fmt.Errorf("read migration file %s: %w", name, readErr)
		}

		cmd.Printf("-- %s\n%s\n\n", name, upSection(string(content)))
	}

	if pending == 0 {
		cmd.Println("No pending migrations. Database is up to date.")
		return nil
	}
	cmd.Printf("%d pending migration(s). Run 'migrate up' to execute them.\n", pending)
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

func runFresh(cmd *cobra.Command, cfg *config) error {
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

	cfg.logger.Warn("dropping all tables", "database", dbname)
	if err := migration.DeleteAllTables(cfg.db); err != nil {
		return fmt.Errorf("delete all tables: %w", err)
	}
	cfg.logger.Info("all tables dropped", "database", dbname)

	// 版本表已被删除，必须构建新 Provider（goose 的版本表创建受实例级 sync.Once 守卫）.
	provider, err := openProvider(cfg)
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
