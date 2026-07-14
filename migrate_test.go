package migrate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gtkit/migratex/migration"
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
	for _, expected := range []string{"up", "down", "down-to", "reset", "status", "pretend", "fresh", "lint"} {
		if !names[expected] {
			t.Fatalf("migrate command tree missing subcommand %q, got %v", expected, names)
		}
	}
	for _, removed := range []string{"pending", "refresh", "redo", "version", "up-to", "up-one"} {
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
		{"down"},
		{"down-to", "0"},
		{"reset"},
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

func TestVersionMatchesPreReleaseState(t *testing.T) {
	if Version != "v0.1.0" {
		t.Fatalf("expected pre-release version v0.1.0, got %s", Version)
	}
}
