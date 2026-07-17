package make

import (
	"bytes"
	"errors"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gtkit/migratex/migration"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMakeModelGeneratesReferenceLayoutByDefault(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "model", "user")

	expectedFiles := []string{
		filepath.Join(tmpDir, "internal/models/model.go"),
		filepath.Join(tmpDir, "internal/models/doc.go"),
		filepath.Join(tmpDir, "internal/models/user.go"),
		filepath.Join(tmpDir, "internal/repository/user/user_i.go"),
		filepath.Join(tmpDir, "internal/repository/user/user_util.go"),
		filepath.Join(tmpDir, "internal/repository/dbtx/dbtx.go"),
	}

	for _, filePath := range expectedFiles {
		assertFileExists(t, filePath)
		assertGoFileParses(t, filePath)
		assertGoFileFormatted(t, filePath)
	}

	modelContent := readFile(t, filepath.Join(tmpDir, "internal/models/user.go"))
	if strings.Contains(modelContent, "TODO") || strings.Contains(modelContent, "FIXME") {
		t.Fatalf("generated model must not contain unfinished markers, got:\n%s", modelContent)
	}
	if !strings.Contains(modelContent, "package models") {
		t.Fatalf("generated model should use models package, got:\n%s", modelContent)
	}
	if !strings.Contains(modelContent, `return "users"`) {
		t.Fatalf("generated model should declare users table, got:\n%s", modelContent)
	}

	repoIContent := readFile(t, filepath.Join(tmpDir, "internal/repository/user/user_i.go"))
	if !strings.Contains(repoIContent, "return dbtx.DB(ctx, r.db)") {
		t.Fatalf("mdbCtx should route through dbtx.DB, got:\n%s", repoIContent)
	}
	if !strings.Contains(repoIContent, `"example.com/testapp/internal/repository/dbtx"`) {
		t.Fatalf("repository should import derived dbtx path, got:\n%s", repoIContent)
	}

	dbtxContent := readFile(t, filepath.Join(tmpDir, "internal/repository/dbtx/dbtx.go"))
	if !strings.Contains(dbtxContent, "package dbtx") || !strings.Contains(dbtxContent, "func DB(") || !strings.Contains(dbtxContent, "func NewManager(") {
		t.Fatalf("dbtx support file should expose DB/NewManager, got:\n%s", dbtxContent)
	}

	repositoryContent := readFile(t, filepath.Join(tmpDir, "internal/repository/user/user_util.go"))
	if !strings.Contains(repositoryContent, `"example.com/testapp/internal/models"`) {
		t.Fatalf("repository should import configured models path, got:\n%s", repositoryContent)
	}
	if !strings.Contains(repositoryContent, "(user models.User, found bool, err error)") {
		t.Fatalf("Get should return (model, found, err), got:\n%s", repositoryContent)
	}
	if !strings.Contains(repositoryContent, "func (r *Repository) ExistsByID(ctx context.Context, id int64) (bool, error)") {
		t.Fatalf("repository should expose strongly-typed ExistsByID, got:\n%s", repositoryContent)
	}
	for _, banned := range []string{"func (r *Repository) IsExist(", "func (r *Repository) GetBy(", "func (r *Repository) All("} {
		if strings.Contains(repositoryContent, banned) {
			t.Fatalf("repository should not contain %q, got:\n%s", banned, repositoryContent)
		}
	}
}

func TestMakeModelDbtxTracksRepositoryDir(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "--repository-dir", "internal/repo", "model", "user")

	dbtxPath := filepath.Join(tmpDir, "internal/repo/dbtx/dbtx.go")
	assertFileExists(t, dbtxPath)
	assertGoFileParses(t, dbtxPath)

	repoIContent := readFile(t, filepath.Join(tmpDir, "internal/repo/user/user_i.go"))
	if !strings.Contains(repoIContent, `"example.com/testapp/internal/repo/dbtx"`) {
		t.Fatalf("dbtx import must track --repository-dir, got:\n%s", repoIContent)
	}
}

func TestMakeModelSkipsExistingDbtx(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "model", "user")

	dbtxPath := filepath.Join(tmpDir, "internal/repository/dbtx/dbtx.go")
	sentinel := "// sentinel: preserved on regeneration\n"
	if err := os.WriteFile(dbtxPath, []byte(sentinel), 0o644); err != nil {
		t.Fatalf("overwrite dbtx: %v", err)
	}

	executeMakeCommand(t, cfg, "model", "order")

	if got := readFile(t, dbtxPath); got != sentinel {
		t.Fatalf("existing dbtx.go must not be overwritten, got:\n%s", got)
	}
}

func TestMakeMigrationSupportsCustomDirectories(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/customapp"}

	executeMakeCommand(t, cfg,
		"--model-dir", "internal/entities",
		"--repository-dir", "internal/data/repositories",
		"--migration-dir", "db/migrations",
		"migration", "create_users_table",
	)

	assertFileExists(t, filepath.Join(tmpDir, "internal/entities/model.go"))
	assertFileExists(t, filepath.Join(tmpDir, "internal/entities/user.go"))
	assertFileExists(t, filepath.Join(tmpDir, "internal/data/repositories/user/user_i.go"))

	migrationPath := globOneMigration(t, tmpDir, "db/migrations", "create_users_table")
	assertMigrationFilenameFormat(t, migrationPath)

	content := readFile(t, migrationPath)
	if !strings.Contains(content, "-- +goose NO TRANSACTION") {
		t.Fatalf("MySQL DDL migration must carry NO TRANSACTION annotation, got:\n%s", content)
	}
	if !strings.Contains(content, "-- +goose Up") || !strings.Contains(content, "-- +goose Down") {
		t.Fatalf("migration must contain paired Up/Down annotations, got:\n%s", content)
	}
	if !strings.Contains(content, "CREATE TABLE `users`") {
		t.Fatalf("create migration should contain explicit CREATE TABLE SQL, got:\n%s", content)
	}
	if strings.Contains(content, "example.com/customapp") {
		t.Fatalf("migration must not reference business packages, got:\n%s", content)
	}
}

func TestMakeMigrationCreatePassesLint(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	executeMakeCommand(t, Config{ProjectName: "example.com/testapp"}, "migration", "create_users_table")

	report, err := migration.Lint(filepath.Join(tmpDir, "database/migrations"))
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("generated create migration should pass lint, got %v", report.Issues)
	}
}

func TestMakeMigrationCreateFromModel(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}
	cfg := Config{ProjectName: "example.com/testapp", DB: db, DDLModels: []any{&ddlUser{}}}

	executeMakeCommand(t, cfg, "migration", "create_users_table", "--from-model")

	migrationPath := globOneMigration(t, tmpDir, "database/migrations", "create_users_table")
	content := readFile(t, migrationPath)
	if !strings.Contains(content, "-- +goose NO TRANSACTION") {
		t.Fatalf("model migration must carry NO TRANSACTION annotation, got:\n%s", content)
	}
	if !strings.Contains(strings.ToUpper(content), "CREATE TABLE") {
		t.Fatalf("model migration must contain generated CREATE TABLE SQL, got:\n%s", content)
	}
	if !strings.Contains(strings.ToUpper(content), "CREATE UNIQUE INDEX") && !strings.Contains(strings.ToUpper(content), "UNIQUE") {
		t.Fatalf("model migration must contain model indexes or constraints, got:\n%s", content)
	}
	quotedTable := (&gorm.Statement{DB: db}).Quote("users")
	if !strings.Contains(content, "DROP TABLE "+quotedTable+";") {
		t.Fatalf("model migration must contain direct DROP TABLE Down SQL, got:\n%s", content)
	}
	if strings.Contains(strings.ToUpper(content), "IF NOT EXISTS") || strings.Contains(strings.ToUpper(content), "IF EXISTS") {
		t.Fatalf("model migration must not contain existence guards, got:\n%s", content)
	}
	if strings.Contains(content, "example.com/testapp") {
		t.Fatalf("model migration must not reference business packages, got:\n%s", content)
	}

	report, err := migration.Lint(filepath.Join(tmpDir, "database/migrations"))
	if err != nil {
		t.Fatalf("lint model migration: %v", err)
	}
	if report.HasErrors() {
		t.Fatalf("model migration must pass lint, got %+v", report.Issues)
	}

	for _, dir := range []string{
		filepath.Join(tmpDir, "internal/models"),
		filepath.Join(tmpDir, "internal/repository"),
	} {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("model migration must not create scaffolding directory %s, got %v", dir, err)
		}
	}
}

func TestMakeMigrationFromModelRejectsInvalidInputWithoutFiles(t *testing.T) {
	tests := []struct {
		name string
		cfg  func(*testing.T) Config
		args []string
	}{
		{
			name: "no registered models",
			cfg: func(t *testing.T) Config {
				t.Helper()
				db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
				if err != nil {
					t.Fatalf("open sqlite database: %v", err)
				}
				return Config{ProjectName: "example.com/testapp", DB: db}
			},
			args: []string{"migration", "create_users_table", "--from-model"},
		},
		{
			name: "missing matching model",
			cfg: func(t *testing.T) Config {
				t.Helper()
				db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
				if err != nil {
					t.Fatalf("open sqlite database: %v", err)
				}
				return Config{ProjectName: "example.com/testapp", DB: db, DDLModels: []any{&ddlOrder{}}}
			},
			args: []string{"migration", "create_users_table", "--from-model"},
		},
		{
			name: "ambiguous matching models",
			cfg: func(t *testing.T) Config {
				t.Helper()
				db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
				if err != nil {
					t.Fatalf("open sqlite database: %v", err)
				}
				return Config{ProjectName: "example.com/testapp", DB: db, DDLModels: []any{&ddlUser{}, &ddlUser{}}}
			},
			args: []string{"migration", "create_users_table", "--from-model"},
		},
		{
			name: "non create migration",
			cfg: func(t *testing.T) Config {
				t.Helper()
				db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
				if err != nil {
					t.Fatalf("open sqlite database: %v", err)
				}
				return Config{ProjectName: "example.com/testapp", DB: db, DDLModels: []any{&ddlUser{}}}
			},
			args: []string{"migration", "add_email_to_users_table", "--from-model"},
		},
		{
			name: "missing database",
			cfg: func(t *testing.T) Config {
				t.Helper()
				return Config{ProjectName: "example.com/testapp", DDLModels: []any{&ddlUser{}}}
			},
			args: []string{"migration", "create_users_table", "--from-model"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			chdirForTest(t, tmpDir)

			if err := executeMakeCommandWithError(tt.cfg(t), tt.args...); err == nil {
				t.Fatal("expected command error")
			}
			assertNoFromModelOutput(t, tmpDir)
		})
	}
}

func TestMakeMigrationDropColumnGeneratesSQLWithManualDown(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "migration", "drop_column_email_from_users_table")

	migrationPath := globOneMigration(t, tmpDir, "database/migrations", "drop_column_email_from_users_table")
	content := readFile(t, migrationPath)
	if !strings.Contains(content, "ALTER TABLE `users` DROP COLUMN `email`;") {
		t.Fatalf("drop column migration should contain explicit DROP COLUMN SQL, got:\n%s", content)
	}
	if !strings.Contains(content, "ADD COLUMN") {
		t.Fatalf("down section should guide manual column recreation, got:\n%s", content)
	}
}

func TestMakeMigrationUpdateGeneratesEmptyUpCaughtByLint(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "migration", "update_users_table")

	migrationPath := globOneMigration(t, tmpDir, "database/migrations", "update_users_table")
	content := readFile(t, migrationPath)
	if strings.Contains(content, "TODO") {
		t.Fatalf("update migration must not contain TODO markers, got:\n%s", content)
	}
	if strings.Contains(content, "AutoMigrate") {
		t.Fatalf("update migration must not use AutoMigrate, got:\n%s", content)
	}

	// 未补全的 update 迁移必须被 lint 以 empty_up 拦截，防止执行半成品.
	report, err := migration.Lint(filepath.Join(tmpDir, "database/migrations"))
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	found := false
	for _, issue := range report.Issues {
		if issue.Code == "empty_up" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("unfilled update migration should be caught by lint as empty_up, got %v", report.Issues)
	}
}

func TestMakeMigrationAddRequiresType(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	err := executeMakeCommandWithError(cfg, "migration", "add_email_to_users_table")
	if err == nil || !strings.Contains(err.Error(), "--type") {
		t.Fatalf("expected missing --type error, got: %v", err)
	}

	migrations, globErr := filepath.Glob(filepath.Join(tmpDir, "database/migrations/*_add_email_to_users_table.sql"))
	if globErr != nil {
		t.Fatalf("glob migration file: %v", globErr)
	}
	if len(migrations) != 0 {
		t.Fatalf("expected no migration file to be generated without --type, got %v", migrations)
	}
}

func TestMakeMigrationAddGeneratesCompleteSQL(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "migration", "--type", "INTEGER", "--not-null", "--default", "0", "add_age_to_users_table")

	migrationPath := globOneMigration(t, tmpDir, "database/migrations", "add_age_to_users_table")
	assertMigrationFilenameFormat(t, migrationPath)

	content := readFile(t, migrationPath)
	if !strings.Contains(content, "ALTER TABLE `users` ADD COLUMN `age` INTEGER NOT NULL DEFAULT 0;") {
		t.Fatalf("expected complete ALTER SQL in Up section, got:\n%s", content)
	}
	if !strings.Contains(content, "ALTER TABLE `users` DROP COLUMN `age`;") {
		t.Fatalf("expected reverse DROP COLUMN in Down section, got:\n%s", content)
	}
	if strings.Contains(content, "IF NOT EXISTS") || strings.Contains(content, "HasColumn") {
		t.Fatalf("migration must not contain idempotency guards, got:\n%s", content)
	}

	report, err := migration.Lint(filepath.Join(tmpDir, "database/migrations"))
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("generated add migration should pass lint, got %v", report.Issues)
	}
}

func TestMakeMigrationAddWithMySQLSpecificClauses(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	executeMakeCommand(t, cfg, "migration",
		"--type", "VARCHAR(64)", "--not-null", "--default", "''",
		"--comment", "支付商户号", "--after", "pay_channel",
		"add_pay_mch_id_to_orders_table",
	)

	migrationPath := globOneMigration(t, tmpDir, "database/migrations", "add_pay_mch_id_to_orders_table")
	content := readFile(t, migrationPath)
	if !strings.Contains(content, "ALTER TABLE `orders` ADD COLUMN `pay_mch_id` VARCHAR(64) NOT NULL DEFAULT '' COMMENT '支付商户号' AFTER `pay_channel`;") {
		t.Fatalf("expected complete MySQL ALTER SQL, got:\n%s", content)
	}
}

func TestMakeMigrationRejectsAddFlagsForOtherActions(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cfg := Config{ProjectName: "example.com/testapp"}

	err := executeMakeCommandWithError(cfg, "migration", "--type", "INTEGER", "create_users_table")
	if err == nil || !strings.Contains(err.Error(), "only valid for add_*") {
		t.Fatalf("expected add-only flag rejection, got: %v", err)
	}
}

func TestNextMigrationVersionUsesUTCTimestamp(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 7, 13, 15, 30, 45, 0, time.UTC)

	got, err := nextMigrationVersion(dir, now)
	if err != nil {
		t.Fatalf("next version: %v", err)
	}
	if got != "20260713153045" {
		t.Fatalf("expected timestamp version, got %s", got)
	}
}

func TestNextMigrationVersionIsStrictlyMonotonic(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 7, 13, 15, 30, 45, 0, time.UTC)

	// 同秒冲突：目录已有相同版本 → 取现有最大版本的下一秒.
	writeFileForTest(t, dir, "20260713153045_create_users_table.sql", "x")
	got, err := nextMigrationVersion(dir, now)
	if err != nil {
		t.Fatalf("next version: %v", err)
	}
	if got != "20260713153046" {
		t.Fatalf("same-second collision should bump to the next second, got %s", got)
	}

	// 目录最大版本领先于当前时间（时钟回拨）→ 仍然递增.
	writeFileForTest(t, dir, "20270101000000_create_orders_table.sql", "x")
	got, err = nextMigrationVersion(dir, now)
	if err != nil {
		t.Fatalf("next version: %v", err)
	}
	if got != "20270101000001" {
		t.Fatalf("clock rollback should still be monotonic, got %s", got)
	}
}

func TestNextMigrationVersionSameSecondWithNanoseconds(t *testing.T) {
	dir := t.TempDir()
	// 真实时钟带纳秒：同秒冲突必须仍进位到下一秒（版本是秒精度）.
	now := time.Date(2026, 7, 13, 15, 30, 45, 123456789, time.UTC)

	writeFileForTest(t, dir, "20260713153045_create_users_table.sql", "x")
	got, err := nextMigrationVersion(dir, now)
	if err != nil {
		t.Fatalf("next version: %v", err)
	}
	if got != "20260713153046" {
		t.Fatalf("nanosecond-precision now must still bump to the next second, got %s", got)
	}
}

func TestNextMigrationVersionRollsOverSecondBoundary(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 7, 13, 15, 59, 59, 0, time.UTC)

	// 秒位 59 的同秒冲突：数字 +1 会产出非法的 ...5960，必须进位到下一分钟.
	writeFileForTest(t, dir, "20260713155959_create_users_table.sql", "x")
	got, err := nextMigrationVersion(dir, now)
	if err != nil {
		t.Fatalf("next version: %v", err)
	}
	if got != "20260713160000" {
		t.Fatalf("second boundary must roll over to a valid timestamp, got %s", got)
	}
}

func TestNextMigrationVersionRejectsInvalidExistingVersion(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 7, 13, 15, 30, 45, 0, time.UTC)

	// 存量版本不是合法时间戳（手工乱写的大数）→ 无法安全递增，拒绝生成.
	writeFileForTest(t, dir, "99999999999999999_bad_table.sql", "x")
	if _, err := nextMigrationVersion(dir, now); err == nil {
		t.Fatal("invalid existing version must refuse generation")
	}
}

func TestNextMigrationVersionRejectsAnyInvalidExistingFile(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 7, 13, 15, 30, 45, 0, time.UTC)

	// 存在"较大且合法"的版本时，"较小但非法"的存量同样必须拦截——
	// 校验覆盖全部 .sql 文件，而不只最大版本.
	writeFileForTest(t, dir, "123_bad_table.sql", "x")
	writeFileForTest(t, dir, "20270101000000_good_table.sql", "x")
	if _, err := nextMigrationVersion(dir, now); err == nil {
		t.Fatal("any invalid existing migration must refuse generation")
	}

	// 无版本前缀的 .sql 与 lint 的 invalid_filename 同样拦截.
	dir2 := t.TempDir()
	writeFileForTest(t, dir2, "notes.sql", "x")
	if _, err := nextMigrationVersion(dir2, now); err == nil {
		t.Fatal("a .sql file without version prefix must refuse generation")
	}
}

func TestMakeMigrationCreateLeavesNoOrphanOnVersionError(t *testing.T) {
	migrationDir := t.TempDir()
	modelDir := t.TempDir()
	repoDir := t.TempDir()
	// 目录中存在非法版本文件 → 版本校验失败，create 不得写出任何脚手架.
	writeFileForTest(t, migrationDir, "123_bad_table.sql", "x")

	cfg := Config{
		ProjectName:  "example.com/testapp",
		MigrationDir: migrationDir, ModelDir: modelDir, RepositoryDir: repoDir,
	}
	if err := executeMakeCommandWithError(cfg, "migration", "create_orders_table"); err == nil {
		t.Fatal("expected version validation error")
	}

	for _, dir := range []string{modelDir, repoDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("failed create must not leave scaffold files in %s, found %v", dir, entries)
		}
	}
}

func TestMakeDDLGeneratesSQLFile(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}

	cfg := Config{
		ProjectName: "example.com/testapp",
		DB:          db,
		DDLModels:   []any{&ddlUser{}},
	}

	executeMakeCommand(t, cfg, "ddl", "users")

	ddlPath := filepath.Join(tmpDir, "database/ddl/create_users_table.sql")
	assertFileExists(t, ddlPath)

	content := readFile(t, ddlPath)
	upper := strings.ToUpper(content)
	if !strings.Contains(upper, "CREATE TABLE") {
		t.Fatalf("DDL should contain CREATE TABLE statement, got:\n%s", content)
	}
	if !strings.Contains(content, "users") {
		t.Fatalf("DDL should reference users table, got:\n%s", content)
	}
	if !strings.Contains(upper, "CREATE UNIQUE INDEX") && !strings.Contains(upper, "UNIQUE") {
		t.Fatalf("DDL should include unique constraint or index for email, got:\n%s", content)
	}
}

func TestNewCommandInstancesAreIsolated(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	executeMakeCommand(t, Config{ProjectName: "example.com/appa", MigrationDir: "a/migrations"},
		"migration", "update_users_table")
	executeMakeCommand(t, Config{ProjectName: "example.com/appb", MigrationDir: "b/migrations"},
		"migration", "update_orders_table")

	aFiles, err := filepath.Glob(filepath.Join(tmpDir, "a/migrations/*_update_users_table.sql"))
	if err != nil || len(aFiles) != 1 {
		t.Fatalf("expected instance A migration in a/migrations, got %v (err=%v)", aFiles, err)
	}
	bFiles, err := filepath.Glob(filepath.Join(tmpDir, "b/migrations/*_update_orders_table.sql"))
	if err != nil || len(bFiles) != 1 {
		t.Fatalf("expected instance B migration in b/migrations, got %v (err=%v)", bFiles, err)
	}
}

func TestGeneratedModelRepositoryDecoupled(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	executeMakeCommand(t, Config{ProjectName: "example.com/app"}, "model", "user")

	modelPath := filepath.Join(tmpDir, "internal/models/user.go")
	repoPath := filepath.Join(tmpDir, "internal/repository/user/user_util.go")
	for _, p := range []string{modelPath, repoPath} {
		assertGoFileParses(t, p)
		assertGoFileFormatted(t, p)
	}

	model := readFile(t, modelPath)
	if !strings.Contains(model, `"encoding/json"`) {
		t.Fatalf("model must serialize via stdlib encoding/json, got:\n%s", model)
	}
	for _, banned := range []string{"paginator", "gtkit/json", "ListPaging"} {
		if strings.Contains(model, banned) {
			t.Fatalf("model must not reference %q, got:\n%s", banned, model)
		}
	}

	repo := readFile(t, repoPath)
	for _, banned := range []string{"paginator", "func (r *Repository) Paginate("} {
		if strings.Contains(repo, banned) {
			t.Fatalf("repository must not reference %q, got:\n%s", banned, repo)
		}
	}
	for _, keep := range []string{
		"func (r *Repository) Get(",
		"func (r *Repository) ExistsByID(",
		"func (r *Repository) CreateOrUpdate(",
	} {
		if !strings.Contains(repo, keep) {
			t.Fatalf("repository must keep %q, got:\n%s", keep, repo)
		}
	}
}

func TestGeneratedCmdDropsRootCmdAssumption(t *testing.T) {
	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	executeMakeCommand(t, Config{ProjectName: "example.com/app"}, "cmd", "backup_database")

	cmdPath := filepath.Join(tmpDir, "cmd/backup_database.go")
	assertGoFileParses(t, cmdPath)
	assertGoFileFormatted(t, cmdPath)

	content := readFile(t, cmdPath)
	for _, banned := range []string{"rootCmd", "func init("} {
		if strings.Contains(content, banned) {
			t.Fatalf("generated command must not assume %q, got:\n%s", banned, content)
		}
	}
	if !strings.Contains(content, "var CmdBackupDatabase") {
		t.Fatalf("generated command must expose exported CmdBackupDatabase, got:\n%s", content)
	}
	if !strings.Contains(content, "AddCommand(cmd.CmdBackupDatabase)") {
		t.Fatalf("generated command should document explicit AddCommand registration, got:\n%s", content)
	}
}

func TestModulePathAutoResolution(t *testing.T) {
	t.Run("go.mod fills import prefix when project name unset", func(t *testing.T) {
		tmpDir := t.TempDir()
		writeFileForTest(t, tmpDir, "go.mod", "module example.com/derived\n\ngo 1.26\n")
		chdirForTest(t, tmpDir)

		executeMakeCommand(t, Config{}, "model", "user")

		repo := readFile(t, filepath.Join(tmpDir, "internal/repository/user/user_util.go"))
		if !strings.Contains(repo, `"example.com/derived/internal/models"`) {
			t.Fatalf("import prefix should come from go.mod, got:\n%s", repo)
		}
	})

	t.Run("explicit project name wins without go.mod", func(t *testing.T) {
		tmpDir := t.TempDir()
		chdirForTest(t, tmpDir)

		executeMakeCommand(t, Config{ProjectName: "example.com/explicit"}, "model", "user")

		repo := readFile(t, filepath.Join(tmpDir, "internal/repository/user/user_util.go"))
		if !strings.Contains(repo, `"example.com/explicit/internal/models"`) {
			t.Fatalf("explicit project name should drive import prefix, got:\n%s", repo)
		}
	})

	t.Run("unresolvable module path errors without writing files", func(t *testing.T) {
		tmpDir := t.TempDir()
		chdirForTest(t, tmpDir)

		err := executeMakeCommandWithError(Config{}, "model", "user")
		if !errors.Is(err, migration.ErrInvalidArgument) {
			t.Fatalf("want ErrInvalidArgument when module path is unresolvable, got: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(tmpDir, "internal")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("failed model generation must not write scaffold, stat internal: %v", statErr)
		}
	})

	t.Run("help stays available without module path", func(t *testing.T) {
		tmpDir := t.TempDir()
		chdirForTest(t, tmpDir)

		if err := executeMakeCommandWithError(Config{}, "--help"); err != nil {
			t.Fatalf("help must not require a module path, got: %v", err)
		}
	})
}

func TestMakeCmdDirIsConfigurable(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		args []string
		want string
	}{
		{"default", Config{ProjectName: "example.com/app"}, []string{"cmd", "sync"}, "cmd/sync.go"},
		{"config", Config{ProjectName: "example.com/app", CmdDir: "internal/commands"}, []string{"cmd", "sync"}, "internal/commands/sync.go"},
		{"flag overrides config", Config{ProjectName: "example.com/app", CmdDir: "internal/commands"}, []string{"cmd", "sync", "--cmd-dir", "internal/other"}, "internal/other/sync.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			chdirForTest(t, tmpDir)
			executeMakeCommand(t, tt.cfg, tt.args...)
			assertFileExists(t, filepath.Join(tmpDir, tt.want))
		})
	}
}

func TestGeneratedScaffoldCompilesInFreshModule(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}

	// go test 以包目录为工作目录：宿主模块根为其上一级，复用其 go.mod require 与 go.sum，
	// 使生成物依赖的 gorm 能从本地模块缓存离线解析（GOPROXY=off），且版本随宿主漂移不失效.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Dir(wd)
	hostMod := readFile(t, filepath.Join(root, "go.mod"))
	hostSum := readFile(t, filepath.Join(root, "go.sum"))

	tmpDir := t.TempDir()
	writeFileForTest(t, tmpDir, "go.mod", replaceModuleLine(hostMod, "example.com/app"))
	writeFileForTest(t, tmpDir, "go.sum", hostSum)

	chdirForTest(t, tmpDir)
	executeMakeCommand(t, Config{ProjectName: "example.com/app"}, "model", "user")

	build := exec.Command(goBin, "build", "./...")
	build.Dir = tmpDir
	build.Env = buildEnvOffline()
	if out, buildErr := build.CombinedOutput(); buildErr != nil {
		t.Fatalf("generated scaffold must compile in a fresh module: %v\n%s", buildErr, out)
	}
}

// replaceModuleLine 把 go.mod 首个 module 指令替换为给定 module path，其余保持不变.
func replaceModuleLine(goMod, modulePath string) string {
	lines := strings.Split(goMod, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "module ") {
			lines[i] = "module " + modulePath
			break
		}
	}
	return strings.Join(lines, "\n")
}

// buildEnvOffline 返回强制离线（仅本地模块缓存）并允许 -mod=mod 自动补全 go.mod 的环境.
func buildEnvOffline() []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "GOPROXY=") || strings.HasPrefix(e, "GOFLAGS=") {
			continue
		}
		env = append(env, e)
	}
	return append(env, "GOPROXY=off", "GOFLAGS=-mod=mod")
}

var migrationFilenameFormat = regexp.MustCompile(`^\d{14,}_[a-z0-9_]+\.sql$`)

func assertMigrationFilenameFormat(t *testing.T, path string) {
	t.Helper()
	base := filepath.Base(path)
	if !migrationFilenameFormat.MatchString(base) {
		t.Fatalf("migration filename must be <14+ digit version>_<name>.sql, got %s", base)
	}
}

func globOneMigration(t *testing.T, tmpDir, migrationDir, suffix string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(tmpDir, migrationDir, "*_"+suffix+".sql"))
	if err != nil {
		t.Fatalf("glob migration file: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("expected exactly one generated migration for %s, got %v", suffix, files)
	}
	return files[0]
}

func writeFileForTest(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func assertNoFromModelOutput(t *testing.T, root string) {
	t.Helper()
	for _, dir := range []string{
		filepath.Join(root, "database/migrations"),
		filepath.Join(root, "internal/models"),
		filepath.Join(root, "internal/repository"),
	} {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		if len(entries) != 0 {
			t.Fatalf("failed model migration must not produce files in %s, found %v", dir, entries)
		}
	}
}

func executeMakeCommand(t *testing.T, cfg Config, args ...string) {
	t.Helper()
	if err := executeMakeCommandWithError(cfg, args...); err != nil {
		t.Fatalf("execute make command %q: %v", strings.Join(args, " "), err)
	}
}

func executeMakeCommandWithError(cfg Config, args ...string) error {
	cmd := NewCommand(cfg)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	return cmd.Execute()
}

func chdirForTest(t *testing.T, dir string) {
	t.Helper()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(oldWD)
	})
}

func assertFileExists(t *testing.T, filePath string) {
	t.Helper()
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat %s: %v", filePath, err)
	}
	if info.IsDir() {
		t.Fatalf("%s is a directory, expected file", filePath)
	}
}

func assertGoFileParses(t *testing.T, filePath string) {
	t.Helper()
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, filePath, nil, parser.ParseComments); err != nil {
		t.Fatalf("parse generated file %s: %v", filePath, err)
	}
}

func assertGoFileFormatted(t *testing.T, filePath string) {
	t.Helper()
	src, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read %s: %v", filePath, err)
	}
	formatted, err := format.Source(src)
	if err != nil {
		t.Fatalf("format %s: %v", filePath, err)
	}
	if !bytes.Equal(src, formatted) {
		t.Fatalf("generated file %s is not gofmt-clean", filePath)
	}
}

func readFile(t *testing.T, filePath string) string {
	t.Helper()
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read %s: %v", filePath, err)
	}
	return string(data)
}

type ddlUser struct {
	ID        int64     `gorm:"column:id;primaryKey;autoIncrement"`
	Email     string    `gorm:"column:email;size:128;not null;uniqueIndex"`
	CreatedAt time.Time `gorm:"column:created_at;not null"`
}

func (ddlUser) TableName() string {
	return "users"
}

type ddlOrder struct {
	ID int64 `gorm:"column:id;primaryKey"`
}

func (ddlOrder) TableName() string {
	return "orders"
}
