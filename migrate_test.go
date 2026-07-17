package migrate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gtkit/migratex/migration"
	"github.com/pressly/goose/v3"
	"github.com/spf13/cobra"
	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// openFakeMySQLForTest 返回方言为 mysql、底层连接为 SQLite 的 gorm.DB.
// 仅用于构造/参数校验类单测：能通过 NewCommands 的方言检查，但不能执行真实迁移.
func openFakeMySQLForTest(t *testing.T) *gorm.DB {
	t.Helper()
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	sqliteDB, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), silent)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	conn, err := sqliteDB.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}

	db, err := gorm.Open(mysqldriver.New(mysqldriver.Config{
		Conn:                      conn,
		SkipInitializeWithVersion: true,
	}), silent)
	if err != nil {
		t.Fatalf("open fake mysql: %v", err)
	}
	return db
}

func executeCommand(cmd *cobra.Command, args ...string) (string, error) {
	buf := &bytes.Buffer{}
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func newFakeCommands(t *testing.T, opts ...Option) *Commands {
	t.Helper()
	opts = append([]Option{WithLogger(&migration.NopLogger{})}, opts...)
	cmds, err := NewCommands(openFakeMySQLForTest(t), opts...)
	if err != nil {
		t.Fatalf("new commands: %v", err)
	}
	return cmds
}

const validMigrationSQL = "-- +goose NO TRANSACTION\n\n-- +goose Up\nCREATE TABLE users (id BIGINT);\n\n-- +goose Down\nDROP TABLE users;\n"

type fakeProvider struct {
	sources       []*goose.Source
	upResults     []*goose.MigrationResult
	upErr         error
	downResult    *goose.MigrationResult
	downErr       error
	downToResults []*goose.MigrationResult
	downToErr     error
	// downSeq 供 --step 多次回滚测试：非 nil 时每次 Down 依次弹出，耗尽后返回
	// goose.ErrNoCurrentVersion（模拟无可回滚）；为 nil 时回退到 downResult/downErr.
	downSeq  []*goose.MigrationResult
	downSeqI int
}

func (p *fakeProvider) Up(context.Context) ([]*goose.MigrationResult, error) {
	return p.upResults, p.upErr
}

func (p *fakeProvider) Down(context.Context) (*goose.MigrationResult, error) {
	if p.downSeq != nil {
		if p.downSeqI >= len(p.downSeq) {
			return nil, goose.ErrNoCurrentVersion
		}
		result := p.downSeq[p.downSeqI]
		p.downSeqI++
		return result, nil
	}
	return p.downResult, p.downErr
}

func (p *fakeProvider) DownTo(context.Context, int64) ([]*goose.MigrationResult, error) {
	return p.downToResults, p.downToErr
}

func (p *fakeProvider) ListSources() []*goose.Source {
	return p.sources
}

func writeValidMigration(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(validMigrationSQL), 0o644); err != nil {
		t.Fatalf("write migration: %v", err)
	}
	return path
}

func migrationResult(path, direction string) *goose.MigrationResult {
	return &goose.MigrationResult{
		Source:    &goose.Source{Path: path},
		Direction: direction,
		Duration:  5 * time.Millisecond,
	}
}

func newTestConfig(t *testing.T, dir string, provider migrationProvider, applied map[int64]time.Time) *config {
	t.Helper()
	cfg := defaultConfig()
	cfg.db = openFakeMySQLForTest(t)
	cfg.migrationDir = dir
	cfg.logger = &migration.NopLogger{}
	cfg.providerOpener = func(*config, bool) (migrationProvider, error) {
		return provider, nil
	}
	cfg.versionReader = func(context.Context, *config) (map[int64]time.Time, error) {
		return applied, nil
	}
	return cfg
}

func executeConfigCommand(cfg *config, args ...string) (string, error) {
	return executeCommand(newMigrateCommand(cfg), args...)
}

func TestNewCommandsRejectsNilDB(t *testing.T) {
	cmds, err := NewCommands(nil)
	if cmds != nil {
		t.Fatalf("expected nil commands on error, got %v", cmds)
	}
	if !errors.Is(err, migration.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument, got %v", err)
	}
}

func TestNewCommandsRejectsNonMySQLDialect(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	cmds, err := NewCommands(db)
	if cmds != nil {
		t.Fatalf("expected nil commands on error, got %v", cmds)
	}
	if !errors.Is(err, migration.ErrUnsupportedDatabase) {
		t.Fatalf("expected ErrUnsupportedDatabase, got %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "mysql") {
		t.Fatalf("error should mention mysql-only support, got %v", err)
	}
}

func TestNewCommandsBuildsBothTrees(t *testing.T) {
	cmds := newFakeCommands(t, WithMigrationDir(t.TempDir()))

	if cmds.Migrate == nil || cmds.Migrate.Use != "migrate" {
		t.Fatalf("expected migrate command tree, got %+v", cmds.Migrate)
	}
	if cmds.Make == nil || cmds.Make.Use != "make" {
		t.Fatalf("expected make command tree, got %+v", cmds.Make)
	}

	names := map[string]bool{}
	for _, sub := range cmds.Migrate.Commands() {
		names[sub.Name()] = true
	}
	for _, expected := range []string{"up", "down", "down-to", "reset", "refresh", "mark-applied", "status", "pretend", "fresh", "lint"} {
		if !names[expected] {
			t.Fatalf("migrate command tree missing subcommand %q, got %v", expected, names)
		}
	}
	for _, removed := range []string{"pending", "redo", "version", "up-to", "up-one"} {
		if names[removed] {
			t.Fatalf("subcommand %q should not exist in the v1 command surface", removed)
		}
	}
}

func TestNewCommandsInstancesAreIsolated(t *testing.T) {
	db := openFakeMySQLForTest(t)

	a, err := NewCommands(db, WithLogger(&migration.NopLogger{}))
	if err != nil {
		t.Fatalf("new commands a: %v", err)
	}
	b, err := NewCommands(db, WithLogger(&migration.NopLogger{}))
	if err != nil {
		t.Fatalf("new commands b: %v", err)
	}

	if a.Migrate == b.Migrate || a.Make == b.Make {
		t.Fatalf("expected independent command trees per NewCommands call")
	}
}

func TestFreshRefusesWithoutForce(t *testing.T) {
	cmds := newFakeCommands(t, WithMigrationDir(t.TempDir()))

	_, execErr := executeCommand(cmds.Migrate, "fresh")
	if !errors.Is(execErr, migration.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument without --force, got %v", execErr)
	}
	if execErr == nil || !strings.Contains(execErr.Error(), "--force") {
		t.Fatalf("refusal should mention --force, got %v", execErr)
	}
}

func TestDestructiveCommandsRefuseWithoutForce(t *testing.T) {
	tests := [][]string{
		{"down"},
		{"down-to", "0"},
		{"reset"},
		{"refresh"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			cmds := newFakeCommands(t, WithMigrationDir(t.TempDir()))
			_, err := executeCommand(cmds.Migrate, args...)
			if !errors.Is(err, migration.ErrInvalidArgument) {
				t.Fatalf("expected ErrInvalidArgument, got %v", err)
			}
			if err == nil || !strings.Contains(err.Error(), "--force") {
				t.Fatalf("refusal should mention --force, got %v", err)
			}
		})
	}
}

func TestDownToRejectsInvalidVersion(t *testing.T) {
	cmds := newFakeCommands(t, WithMigrationDir(t.TempDir()))

	for _, raw := range []string{"abc", "1.5"} {
		_, err := executeCommand(cmds.Migrate, "down-to", raw)
		if !errors.Is(err, migration.ErrInvalidArgument) {
			t.Fatalf("down-to %q: expected ErrInvalidArgument, got %v", raw, err)
		}
	}

	// 负数需要 -- 分隔，否则被 cobra 解析为 flag.
	if _, err := executeCommand(cmds.Migrate, "down-to", "--", "-1"); !errors.Is(err, migration.ErrInvalidArgument) {
		t.Fatalf("down-to -1: expected ErrInvalidArgument, got %v", err)
	}
}

func TestNewCommandsSkipsNilOption(t *testing.T) {
	dir := t.TempDir()
	cmds, err := NewCommands(openFakeMySQLForTest(t), nil, WithLogger(&migration.NopLogger{}), WithMigrationDir(dir))
	if err != nil {
		t.Fatalf("nil option must be skipped, got error: %v", err)
	}

	// nil 之后的 Option 仍生效：空目录 lint 通过.
	if _, err := executeCommand(cmds.Migrate, "lint"); err != nil {
		t.Fatalf("options after nil should still apply, lint got: %v", err)
	}
}

func TestWriteCommandsRefuseLintErrors(t *testing.T) {
	dir := t.TempDir()
	// drop 骨架形态：Up 完整、Down 仅注释占位——goose 会把空 Down 当成功回滚.
	unfinishedDrop := "-- +goose NO TRANSACTION\n\n-- +goose Up\nDROP TABLE users;\n\n-- +goose Down\n-- 在此填写完整的 CREATE TABLE 语句以支持回滚。\n"
	if err := os.WriteFile(filepath.Join(dir, "20260713000100_drop_users_table.sql"), []byte(unfinishedDrop), 0o644); err != nil {
		t.Fatalf("write migration: %v", err)
	}

	cmds := newFakeCommands(t, WithMigrationDir(dir))
	for _, args := range [][]string{
		{"up"},
		{"down", "--force"},
		{"down", "--force", "--step", "3"},
		{"down-to", "--force", "0"},
		{"reset", "--force"},
		{"refresh", "--force"},
		{"mark-applied", "--force"},
		{"fresh", "--force"},
	} {
		out, err := executeCommand(cmds.Migrate, args...)
		if !errors.Is(err, migration.ErrLintFailed) {
			t.Fatalf("%v: expected ErrLintFailed before touching the database, got %v (output: %s)", args, err, out)
		}
		if !strings.Contains(err.Error(), "empty_down") {
			t.Fatalf("%v: refusal should mention empty_down, got %v", args, err)
		}
	}
}

func TestLintCommandFailsOnErrors(t *testing.T) {
	dir := t.TempDir()
	unfinished := "-- +goose NO TRANSACTION\n\n-- +goose Up\n\n-- +goose Down\n"
	if err := os.WriteFile(filepath.Join(dir, "20260713000100_update_users_table.sql"), []byte(unfinished), 0o644); err != nil {
		t.Fatalf("write migration: %v", err)
	}

	cmds := newFakeCommands(t, WithMigrationDir(dir))
	out, err := executeCommand(cmds.Migrate, "lint")
	if !errors.Is(err, migration.ErrLintFailed) {
		t.Fatalf("expected ErrLintFailed, got %v", err)
	}
	if !strings.Contains(out, "empty_up") {
		t.Fatalf("lint output should mention empty_up, got:\n%s", out)
	}
}

func TestLintCommandStrictFailsOnWarnings(t *testing.T) {
	dir := t.TempDir()
	ddlWithoutAnnotation := "-- +goose Up\nALTER TABLE users ADD COLUMN email VARCHAR(128);\n\n-- +goose Down\nALTER TABLE users DROP COLUMN email;\n"
	if err := os.WriteFile(filepath.Join(dir, "20260713000100_add_email_to_users_table.sql"), []byte(ddlWithoutAnnotation), 0o644); err != nil {
		t.Fatalf("write migration: %v", err)
	}

	cmds := newFakeCommands(t, WithMigrationDir(dir))

	if _, err := executeCommand(cmds.Migrate, "lint"); err != nil {
		t.Fatalf("warnings alone should pass default lint, got %v", err)
	}
	if _, err := executeCommand(cmds.Migrate, "lint", "--strict"); !errors.Is(err, migration.ErrLintFailed) {
		t.Fatalf("expected ErrLintFailed under --strict, got %v", err)
	}
}

func TestLintCommandPassesOnCleanDir(t *testing.T) {
	cmds := newFakeCommands(t, WithMigrationDir(t.TempDir()))
	out, err := executeCommand(cmds.Migrate, "lint")
	if err != nil {
		t.Fatalf("clean dir lint: %v", err)
	}
	if !strings.Contains(out, "No issues found") {
		t.Fatalf("expected pass message, got:\n%s", out)
	}
}

func TestUpSectionExtractsSQL(t *testing.T) {
	content := "-- +goose NO TRANSACTION\n\n-- +goose Up\nCREATE TABLE users (id INT);\n\n-- +goose Down\nDROP TABLE users;\n"
	got := upSection(content)
	if got != "CREATE TABLE users (id INT);" {
		t.Fatalf("unexpected up section: %q", got)
	}
}

func TestVersionIsValidTag(t *testing.T) {
	if !regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(Version) {
		t.Fatalf("Version must be a valid vMAJOR.MINOR.PATCH tag, got %q", Version)
	}
}

func TestOptionsApplyValidValues(t *testing.T) {
	cfg := defaultConfig()
	logger := &migration.NopLogger{}
	models := []any{struct{ ID int64 }{}, struct{ Name string }{}}

	WithProjectName("example.com/shop")(cfg)
	WithMigrationDir("database/../migrations")(cfg)
	WithModelDir("internal/../models")(cfg)
	WithRepositoryDir("internal/../repository")(cfg)
	WithDDLDir("database/../ddl")(cfg)
	WithTimeout(time.Second)(cfg)
	WithLogger(logger)(cfg)
	WithDDLModels(models...)(cfg)

	if cfg.projectName != "example.com/shop" || cfg.migrationDir != "migrations" || cfg.modelDir != "models" || cfg.repositoryDir != "repository" || cfg.ddlDir != "ddl" {
		t.Fatalf("options did not apply paths and project: %+v", cfg)
	}
	if cfg.timeout != time.Second || cfg.logger != logger || len(cfg.ddlModels) != len(models) {
		t.Fatalf("options did not apply timeout/logger/models: %+v", cfg)
	}
}

func TestNewCommandsRejectsInvalidOptions(t *testing.T) {
	tests := []struct {
		name string
		opt  Option
	}{
		{name: "empty project name", opt: WithProjectName("")},
		{name: "empty migration directory", opt: WithMigrationDir("")},
		{name: "empty model directory", opt: WithModelDir("")},
		{name: "empty repository directory", opt: WithRepositoryDir("")},
		{name: "empty DDL directory", opt: WithDDLDir("")},
		{name: "empty command directory", opt: WithCmdDir("")},
		{name: "non-positive timeout", opt: WithTimeout(0)},
		{name: "nil logger", opt: WithLogger(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmds, err := NewCommands(openFakeMySQLForTest(t), tt.opt)
			if cmds != nil {
				t.Fatalf("expected nil commands, got %+v", cmds)
			}
			if !errors.Is(err, migration.ErrInvalidArgument) {
				t.Fatalf("expected ErrInvalidArgument, got %v", err)
			}
		})
	}
}

func TestRunUp(t *testing.T) {
	dir := t.TempDir()
	path := writeValidMigration(t, dir, "20260714000100_create_users_table.sql")

	tests := []struct {
		name     string
		provider *fakeProvider
		want     string
		wantErr  string
	}{
		{
			name:     "applies migrations",
			provider: &fakeProvider{upResults: []*goose.MigrationResult{migrationResult(path, "up")}},
			want:     "Migrations completed (1 applied).",
		},
		{
			name:     "up to date",
			provider: &fakeProvider{},
			want:     "Database is up to date.",
		},
		{
			name:     "provider failure",
			provider: &fakeProvider{upErr: errors.New("database unavailable")},
			wantErr:  "migrate up: database unavailable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := executeConfigCommand(newTestConfig(t, dir, tt.provider, nil), "up")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil || !strings.Contains(out, tt.want) {
				t.Fatalf("unexpected up result: err=%v output=%q", err, out)
			}
		})
	}
}

func TestRunDown(t *testing.T) {
	dir := t.TempDir()
	path := writeValidMigration(t, dir, "20260714000100_create_users_table.sql")

	tests := []struct {
		name     string
		provider *fakeProvider
		want     string
		wantErr  string
	}{
		{
			name:     "rolls back migration",
			provider: &fakeProvider{downResult: migrationResult(path, "down")},
			want:     "Rolled back 1 migration(s).",
		},
		{
			name:     "nothing to roll back",
			provider: &fakeProvider{downErr: goose.ErrNoCurrentVersion},
			want:     "Nothing to roll back.",
		},
		{
			name:     "provider failure",
			provider: &fakeProvider{downErr: errors.New("rollback failed")},
			wantErr:  "migrate down: rollback failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := executeConfigCommand(newTestConfig(t, dir, tt.provider, nil), "down", "--force")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil || !strings.Contains(out, tt.want) {
				t.Fatalf("unexpected down result: err=%v output=%q", err, out)
			}
		})
	}
}

// TestRollbackAtMost 直接覆盖多步回滚的循环/计数/命中"无可回滚"即停逻辑（不涉及锁）.
func TestRollbackAtMost(t *testing.T) {
	path := "20260714000100_create_users_table.sql"

	t.Run("stops early when nothing left to roll back", func(t *testing.T) {
		provider := &fakeProvider{downSeq: []*goose.MigrationResult{
			migrationResult(path, "down"),
			migrationResult(path, "down"),
			migrationResult(path, "down"),
		}}
		results, err := rollbackAtMost(context.Background(), provider, 5)
		if err != nil || len(results) != 3 {
			t.Fatalf("expected 3 rollbacks, got %d (err=%v)", len(results), err)
		}
	})

	t.Run("rolls back exactly n when more are applied", func(t *testing.T) {
		provider := &fakeProvider{downSeq: []*goose.MigrationResult{
			migrationResult(path, "down"), migrationResult(path, "down"),
			migrationResult(path, "down"), migrationResult(path, "down"),
			migrationResult(path, "down"),
		}}
		results, err := rollbackAtMost(context.Background(), provider, 2)
		if err != nil || len(results) != 2 {
			t.Fatalf("expected 2 rollbacks, got %d (err=%v)", len(results), err)
		}
		if provider.downSeqI != 2 {
			t.Fatalf("expected exactly 2 Down calls, got %d", provider.downSeqI)
		}
	})

	t.Run("wraps a real rollback failure", func(t *testing.T) {
		provider := &fakeProvider{downErr: errors.New("rollback failed")}
		if _, err := rollbackAtMost(context.Background(), provider, 3); err == nil || !strings.Contains(err.Error(), "migrate down: rollback failed") {
			t.Fatalf("expected wrapped rollback failure, got %v", err)
		}
	})
}

func TestRunDownStep(t *testing.T) {
	dir := t.TempDir()
	writeValidMigration(t, dir, "20260714000100_create_users_table.sql")

	t.Run("invalid step is rejected before touching the database", func(t *testing.T) {
		for _, raw := range []string{"0", "abc"} {
			_, err := executeConfigCommand(newTestConfig(t, dir, &fakeProvider{}, nil), "down", "--step", raw)
			if raw == "0" && !errors.Is(err, migration.ErrInvalidArgument) {
				t.Fatalf("down --step=0: expected ErrInvalidArgument, got %v", err)
			}
			if err == nil {
				t.Fatalf("down --step=%q: expected error, got nil", raw)
			}
		}
		// 负数需要 -- 分隔，否则被 cobra 解析为 flag.
		if _, err := executeConfigCommand(newTestConfig(t, dir, &fakeProvider{}, nil), "down", "--step", "--", "-1"); err == nil {
			t.Fatal("down --step=-1: expected error, got nil")
		}
	})

	t.Run("step > 1 requires at least two connections", func(t *testing.T) {
		cfg := newTestConfig(t, dir, &fakeProvider{}, nil)
		sqlDB, err := cfg.db.DB()
		if err != nil {
			t.Fatalf("get sql.DB: %v", err)
		}
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { sqlDB.SetMaxOpenConns(0) })

		_, err = executeConfigCommand(cfg, "down", "--force", "--step", "3")
		if !errors.Is(err, migration.ErrInvalidArgument) || !strings.Contains(err.Error(), "at least 2 connections") {
			t.Fatalf("expected multi-step connection refusal, got %v", err)
		}
	})
}

func TestVersionsToMark(t *testing.T) {
	sources := []*goose.Source{
		{Version: 20260714000300},
		{Version: 20260714000100},
		{Version: 20260714000200},
		{Version: 0}, // goose 初始化哨兵，必须忽略.
	}
	applied := map[int64]time.Time{20260714000100: time.Now()}

	t.Run("returns sorted pending versions", func(t *testing.T) {
		got := versionsToMark(sources, applied, 0, false)
		want := []int64{20260714000200, 20260714000300}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("unexpected pending versions: %v", got)
		}
	})

	t.Run("--to bounds the upper version", func(t *testing.T) {
		got := versionsToMark(sources, applied, 20260714000200, true)
		if len(got) != 1 || got[0] != 20260714000200 {
			t.Fatalf("expected only version <= to, got %v", got)
		}
	})

	t.Run("no pending returns empty", func(t *testing.T) {
		allApplied := map[int64]time.Time{20260714000100: {}, 20260714000200: {}, 20260714000300: {}}
		if got := versionsToMark(sources, allApplied, 0, false); len(got) != 0 {
			t.Fatalf("expected empty, got %v", got)
		}
	})
}

func TestRunMarkAppliedValidation(t *testing.T) {
	dir := t.TempDir()
	appliedPath := writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	provider := &fakeProvider{sources: []*goose.Source{{Path: appliedPath, Version: 20260714000100}}}

	t.Run("refuses without --force", func(t *testing.T) {
		_, err := executeConfigCommand(newTestConfig(t, dir, provider, nil), "mark-applied")
		if !errors.Is(err, migration.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument without --force, got %v", err)
		}
		if err == nil || !strings.Contains(err.Error(), "--force") {
			t.Fatalf("refusal should mention --force, got %v", err)
		}
	})

	t.Run("rejects invalid --to", func(t *testing.T) {
		for _, raw := range []string{"abc", "0", "1.5"} {
			_, err := executeConfigCommand(newTestConfig(t, dir, provider, nil), "mark-applied", "--force", "--to", raw)
			if !errors.Is(err, migration.ErrInvalidArgument) {
				t.Fatalf("mark-applied --to %q: expected ErrInvalidArgument, got %v", raw, err)
			}
		}
	})
	// 无 pending 的成功 no-op、幂等与实际写入均在锁内，见集成测试 TestIntegrationMarkAppliedBaseline.
}

func TestRunRefreshRejectsSingleConnectionPool(t *testing.T) {
	dir := t.TempDir()
	writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	cfg := newTestConfig(t, dir, &fakeProvider{}, nil)
	sqlDB, err := cfg.db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.SetMaxOpenConns(0) })

	_, err = executeConfigCommand(cfg, "refresh", "--force")
	if !errors.Is(err, migration.ErrInvalidArgument) || !strings.Contains(err.Error(), "at least 2 connections") {
		t.Fatalf("expected single-connection refusal, got %v", err)
	}
}

func TestRunDownToAndReset(t *testing.T) {
	dir := t.TempDir()
	path := writeValidMigration(t, dir, "20260714000100_create_users_table.sql")

	t.Run("down to applies rollbacks", func(t *testing.T) {
		provider := &fakeProvider{downToResults: []*goose.MigrationResult{migrationResult(path, "down")}}
		out, err := executeConfigCommand(newTestConfig(t, dir, provider, nil), "down-to", "--force", "20260714000000")
		if err != nil || !strings.Contains(out, "Rolled back 1 migration(s).") {
			t.Fatalf("unexpected down-to result: err=%v output=%q", err, out)
		}
	})

	t.Run("down to has nothing to roll back", func(t *testing.T) {
		out, err := executeConfigCommand(newTestConfig(t, dir, &fakeProvider{}, nil), "down-to", "--force", "0")
		if err != nil || !strings.Contains(out, "Nothing to roll back.") {
			t.Fatalf("unexpected down-to empty result: err=%v output=%q", err, out)
		}
	})

	t.Run("down to wraps provider failure", func(t *testing.T) {
		provider := &fakeProvider{downToErr: errors.New("rollback failed")}
		_, err := executeConfigCommand(newTestConfig(t, dir, provider, nil), "down-to", "--force", "0")
		if err == nil || !strings.Contains(err.Error(), "migrate down-to 0: rollback failed") {
			t.Fatalf("unexpected down-to error: %v", err)
		}
	})

	t.Run("reset applies rollbacks", func(t *testing.T) {
		provider := &fakeProvider{downToResults: []*goose.MigrationResult{migrationResult(path, "down")}}
		out, err := executeConfigCommand(newTestConfig(t, dir, provider, nil), "reset", "--force")
		if err != nil || !strings.Contains(out, "Reset completed (1 rolled back).") {
			t.Fatalf("unexpected reset result: err=%v output=%q", err, out)
		}
	})

	t.Run("reset has nothing to roll back", func(t *testing.T) {
		out, err := executeConfigCommand(newTestConfig(t, dir, &fakeProvider{}, nil), "reset", "--force")
		if err != nil || !strings.Contains(out, "Nothing to roll back.") {
			t.Fatalf("unexpected reset empty result: err=%v output=%q", err, out)
		}
	})
}

func TestStatusAndPretendUseVersionReader(t *testing.T) {
	dir := t.TempDir()
	appliedPath := writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	pendingPath := writeValidMigration(t, dir, "20260714000200_add_email_to_users_table.sql")
	provider := &fakeProvider{sources: []*goose.Source{
		{Path: appliedPath, Version: 20260714000100},
		{Path: pendingPath, Version: 20260714000200},
	}}
	appliedAt := time.Date(2026, time.July, 14, 1, 2, 3, 0, time.UTC)
	cfg := newTestConfig(t, dir, provider, map[int64]time.Time{
		20260714000100: appliedAt,
		20260713000100: appliedAt,
	})

	out, err := executeConfigCommand(cfg, "status")
	if err != nil || !strings.Contains(out, "Current version: 20260714000100") || !strings.Contains(out, "applied") || !strings.Contains(out, "pending") || !strings.Contains(out, "orphan version 20260713000100") {
		t.Fatalf("unexpected status result: err=%v output=%q", err, out)
	}

	out, err = executeConfigCommand(cfg, "pretend")
	if err != nil || !strings.Contains(out, "20260714000200_add_email_to_users_table.sql") || !strings.Contains(out, "CREATE TABLE users") || !strings.Contains(out, "1 pending migration(s).") {
		t.Fatalf("unexpected pretend result: err=%v output=%q", err, out)
	}
}

func TestStatusAndPretendErrors(t *testing.T) {
	dir := t.TempDir()
	provider := &fakeProvider{sources: []*goose.Source{{Path: "missing.sql", Version: 20260714000100}}}
	cfg := newTestConfig(t, dir, provider, nil)
	cfg.versionReader = func(context.Context, *config) (map[int64]time.Time, error) {
		return nil, errors.New("version table unavailable")
	}

	for _, args := range [][]string{{"status"}, {"pretend"}} {
		if _, err := executeConfigCommand(cfg, args...); err == nil || !strings.Contains(err.Error(), "version table unavailable") {
			t.Fatalf("%v: unexpected version read error: %v", args, err)
		}
	}

	cfg.versionReader = func(context.Context, *config) (map[int64]time.Time, error) {
		return nil, nil
	}
	if _, err := executeConfigCommand(cfg, "pretend"); err == nil || !strings.Contains(err.Error(), "read migration file missing.sql") {
		t.Fatalf("unexpected pretend read error: %v", err)
	}
}

func TestPretendReportsNoPendingMigrations(t *testing.T) {
	dir := t.TempDir()
	path := writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	provider := &fakeProvider{sources: []*goose.Source{{Path: path, Version: 20260714000100}}}
	out, err := executeConfigCommand(newTestConfig(t, dir, provider, map[int64]time.Time{20260714000100: time.Now()}), "pretend")
	if err != nil || !strings.Contains(out, "No pending migrations. Database is up to date.") {
		t.Fatalf("unexpected empty pretend result: err=%v output=%q", err, out)
	}
}

func TestPretendAllowsMissingMigrationDirWithoutPendingSources(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	out, err := executeConfigCommand(newTestConfig(t, dir, &fakeProvider{}, nil), "pretend")
	if err != nil || !strings.Contains(out, "No pending migrations. Database is up to date.") {
		t.Fatalf("unexpected missing-dir pretend result: err=%v output=%q", err, out)
	}
}

func TestRunFreshRejectsSingleConnectionPool(t *testing.T) {
	dir := t.TempDir()
	writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	cfg := newTestConfig(t, dir, &fakeProvider{}, nil)
	sqlDB, err := cfg.db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.SetMaxOpenConns(0) })

	_, err = executeConfigCommand(cfg, "fresh", "--force")
	if !errors.Is(err, migration.ErrInvalidArgument) || !strings.Contains(err.Error(), "at least 2 connections") {
		t.Fatalf("expected single-connection refusal, got %v", err)
	}
}

func TestProviderAndVersionReaderFailuresAreWrapped(t *testing.T) {
	dir := t.TempDir()
	writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	cfg := newTestConfig(t, dir, &fakeProvider{}, nil)
	cfg.providerOpener = func(*config, bool) (migrationProvider, error) {
		return nil, errors.New("provider unavailable")
	}

	for _, args := range [][]string{{"up"}, {"down", "--force"}, {"down-to", "--force", "0"}, {"reset", "--force"}, {"status"}, {"pretend"}} {
		if _, err := executeConfigCommand(cfg, args...); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
			t.Fatalf("%v: expected provider error, got %v", args, err)
		}
	}
}

func TestAppliedVersionsWrapsDatabaseErrors(t *testing.T) {
	cfg := defaultConfig()
	cfg.db = openFakeMySQLForTest(t)
	_, err := appliedVersions(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "check version table existence") {
		t.Fatalf("expected version table check error, got %v", err)
	}
}

func TestPrintResultsAndNothingToRollback(t *testing.T) {
	cmd := &cobra.Command{}
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	printResults(cmd, []*goose.MigrationResult{migrationResult("nested/20260714000100_create_users_table.sql", "up")})
	if !strings.Contains(buf.String(), "up 20260714000100_create_users_table.sql") {
		t.Fatalf("unexpected result output: %q", buf.String())
	}
	if !isNothingToRollback(goose.ErrNoCurrentVersion) || !isNothingToRollback(goose.ErrNoNextVersion) || isNothingToRollback(errors.New("other")) {
		t.Fatal("unexpected rollback error classification")
	}
}

func TestNewGooseProviderCollectsSourcesWithoutLock(t *testing.T) {
	dir := t.TempDir()
	writeValidMigration(t, dir, "20260714000100_create_users_table.sql")
	cfg := defaultConfig()
	cfg.db = openFakeMySQLForTest(t)
	cfg.migrationDir = dir
	cfg.logger = &migration.NopLogger{}

	provider, err := newGooseProvider(cfg, false)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	sources := provider.ListSources()
	if len(sources) != 1 || sources[0].Version != 20260714000100 {
		t.Fatalf("unexpected sources: %+v", sources)
	}
}
