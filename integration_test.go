package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gtkit/migratex/migration"
	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// 集成测试需要真实 MySQL：设置 MIGRATEX_MYSQL_DSN 指向一个专用测试库后运行。
// ⚠️ 测试会清空目标库的全部表，禁止指向任何有数据的库。
// DSN 必须带 parseTime=true（goose 读取版本表时间戳需要），例如：
//
//	MIGRATEX_MYSQL_DSN='root:root@tcp(127.0.0.1:3306)/migratex_test?parseTime=true' go test ./...
func openMySQLForIntegration(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("MIGRATEX_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MIGRATEX_MYSQL_DSN to run MySQL integration tests (the target database will be WIPED)")
	}

	db, err := gorm.Open(mysqldriver.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	if err := migration.DeleteAllTables(context.Background(), db); err != nil {
		t.Fatalf("clean database before test: %v", err)
	}
	t.Cleanup(func() {
		_ = migration.DeleteAllTables(context.Background(), db)
	})
	return db
}

const (
	integrationCreateUsers = `-- +goose NO TRANSACTION

-- +goose Up
CREATE TABLE users (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    name VARCHAR(64) NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE users;
`
	integrationAddEmail = "-- +goose NO TRANSACTION\n\n-- +goose Up\nALTER TABLE users ADD COLUMN email VARCHAR(128) NOT NULL DEFAULT '';\n\n-- +goose Down\nALTER TABLE users DROP COLUMN email;\n"
)

func writeIntegrationMigration(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write migration %s: %v", name, err)
	}
}

func newIntegrationCommands(t *testing.T, db *gorm.DB, dir string) *Commands {
	t.Helper()
	cmds, err := NewCommands(db, WithMigrationDir(dir), WithLogger(&migration.NopLogger{}))
	if err != nil {
		t.Fatalf("new commands: %v", err)
	}
	return cmds
}

func TestIntegrationUpStatusDownResetFlow(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	writeIntegrationMigration(t, dir, "20260713000200_add_email_to_users_table.sql", integrationAddEmail)
	cmds := newIntegrationCommands(t, db, dir)

	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}
	if !db.Migrator().HasTable("users") || !db.Migrator().HasColumn("users", "email") {
		t.Fatal("expected users table with email column after up")
	}

	out, err := executeCommand(cmds.Migrate, "up")
	if err != nil {
		t.Fatalf("second up: %v", err)
	}
	if !strings.Contains(out, "up to date") {
		t.Fatalf("second up should be a no-op, got:\n%s", out)
	}

	out, err = executeCommand(cmds.Migrate, "status")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "Current version: 20260713000200") {
		t.Fatalf("status should show current version, got:\n%s", out)
	}
	if strings.Count(out, "applied") != 2 {
		t.Fatalf("status should show 2 applied migrations, got:\n%s", out)
	}

	if _, err := executeCommand(cmds.Migrate, "down"); err != nil {
		t.Fatalf("down: %v", err)
	}
	if db.Migrator().HasColumn("users", "email") {
		t.Fatal("down should roll back only the latest migration")
	}
	if !db.Migrator().HasTable("users") {
		t.Fatal("down must not roll back earlier migrations")
	}

	if _, err := executeCommand(cmds.Migrate, "reset"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if db.Migrator().HasTable("users") {
		t.Fatal("reset should roll back all migrations")
	}
}

func TestIntegrationDownToVersion(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	writeIntegrationMigration(t, dir, "20260713000200_add_email_to_users_table.sql", integrationAddEmail)
	cmds := newIntegrationCommands(t, db, dir)

	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}
	if _, err := executeCommand(cmds.Migrate, "down-to", "20260713000100"); err != nil {
		t.Fatalf("down-to: %v", err)
	}
	if db.Migrator().HasColumn("users", "email") {
		t.Fatal("down-to should roll back versions above the target")
	}
	if !db.Migrator().HasTable("users") {
		t.Fatal("down-to must keep the target version applied")
	}
}

func TestIntegrationPretendDoesNotExecute(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	cmds := newIntegrationCommands(t, db, dir)

	out, err := executeCommand(cmds.Migrate, "pretend")
	if err != nil {
		t.Fatalf("pretend: %v", err)
	}
	if !strings.Contains(out, "CREATE TABLE users") {
		t.Fatalf("pretend should print the Up SQL, got:\n%s", out)
	}
	if db.Migrator().HasTable("users") {
		t.Fatal("pretend must not execute any SQL")
	}
}

func TestIntegrationMissingVersionFailsLoudly(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	writeIntegrationMigration(t, dir, "20260713000300_add_email_to_users_table.sql", integrationAddEmail)
	cmds := newIntegrationCommands(t, db, dir)

	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}

	// 事后插入一个低于当前版本的迁移：必须报错，而不是被静默跳过.
	writeIntegrationMigration(t, dir, "20260713000200_add_status_to_users_table.sql",
		"-- +goose NO TRANSACTION\n\n-- +goose Up\nALTER TABLE users ADD COLUMN status VARCHAR(16) NOT NULL DEFAULT '';\n\n-- +goose Down\nALTER TABLE users DROP COLUMN status;\n")

	if _, err := executeCommand(cmds.Migrate, "up"); err == nil {
		t.Fatal("out-of-order migration must fail loudly, got nil error")
	}
	if db.Migrator().HasColumn("users", "status") {
		t.Fatal("out-of-order migration must not be applied")
	}
}

func TestIntegrationStatusReportsOrphanVersions(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	cmds := newIntegrationCommands(t, db, dir)

	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}

	// 删除已应用迁移的源文件，再放入一个新的 pending 迁移：
	// goose 的 Status 看不到孤儿版本，migratex 必须补充报告.
	if err := os.Remove(filepath.Join(dir, "20260713000100_create_users_table.sql")); err != nil {
		t.Fatalf("remove applied migration file: %v", err)
	}
	writeIntegrationMigration(t, dir, "20260713000200_add_email_to_users_table.sql", integrationAddEmail)

	out, err := executeCommand(cmds.Migrate, "status")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "orphan version 20260713000100") {
		t.Fatalf("status should report the orphan version, got:\n%s", out)
	}
	if strings.Contains(out, "orphan version 0") {
		t.Fatalf("goose init version 0 must not be reported as orphan, got:\n%s", out)
	}
}

func TestIntegrationFreshDropsAndReapplies(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	cmds := newIntegrationCommands(t, db, dir)

	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := db.Exec("INSERT INTO users (name) VALUES ('alice')").Error; err != nil {
		t.Fatalf("insert seed row: %v", err)
	}

	_, err := executeCommand(cmds.Migrate, "fresh")
	if !errors.Is(err, migration.ErrInvalidArgument) {
		t.Fatalf("fresh without --force must refuse, got %v", err)
	}

	if _, err := executeCommand(cmds.Migrate, "fresh", "--force"); err != nil {
		t.Fatalf("fresh --force: %v", err)
	}
	if !db.Migrator().HasTable("users") {
		t.Fatal("fresh should re-apply migrations after dropping all tables")
	}
	var count int64
	if err := db.Table("users").Count(&count).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 0 {
		t.Fatalf("fresh should wipe data, got %d rows", count)
	}
}

func TestIntegrationFailedMigrationNotRecordedAndRetryable(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	// 第二条语句必然失败（表不存在）：验证失败即停、版本不记录、修复后可重试.
	badName := "20260713000200_add_email_to_users_table.sql"
	writeIntegrationMigration(t, dir, badName,
		"-- +goose NO TRANSACTION\n\n-- +goose Up\nALTER TABLE users ADD COLUMN email VARCHAR(128) NOT NULL DEFAULT '';\nALTER TABLE no_such_table ADD COLUMN x INT;\n\n-- +goose Down\nALTER TABLE users DROP COLUMN email;\n")
	cmds := newIntegrationCommands(t, db, dir)

	_, err := executeCommand(cmds.Migrate, "up")
	if err == nil {
		t.Fatal("up must fail when a statement errors")
	}
	if !strings.Contains(err.Error(), "20260713000200") {
		t.Fatalf("error should identify the failing migration, got %v", err)
	}

	// 失败版本不得记入版本表；第一条语句已生效（MySQL DDL 非事务，README 有恢复流程）.
	var recorded int64
	if err := db.Table("goose_db_version").Where("version_id = ?", 20260713000200).Count(&recorded).Error; err != nil {
		t.Fatalf("count version rows: %v", err)
	}
	if recorded != 0 {
		t.Fatal("failed migration must not be recorded in the version table")
	}
	if !db.Migrator().HasColumn("users", "email") {
		t.Fatal("expected the first statement to have taken effect (MySQL DDL is non-transactional)")
	}

	// 人工恢复：回滚已生效的部分语句后重跑，迁移应成功并记录.
	if err := db.Exec("ALTER TABLE users DROP COLUMN email").Error; err != nil {
		t.Fatalf("manual repair: %v", err)
	}
	writeIntegrationMigration(t, dir, badName, integrationAddEmail)
	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("retry after repair should succeed, got %v", err)
	}
	if err := db.Table("goose_db_version").Where("version_id = ?", 20260713000200).Count(&recorded).Error; err != nil {
		t.Fatalf("count version rows: %v", err)
	}
	if recorded != 1 {
		t.Fatalf("repaired migration should be recorded exactly once, got %d", recorded)
	}
}

func TestIntegrationConcurrentUpIsSerialized(t *testing.T) {
	db := openMySQLForIntegration(t)
	dsn := os.Getenv("MIGRATEX_MYSQL_DSN")
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)

	// 两条独立连接上的两个实例并发 up，advisory lock 必须使其串行.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		conn, err := gorm.Open(mysqldriver.Open(dsn), &gorm.Config{})
		if err != nil {
			t.Fatalf("open mysql conn %d: %v", i, err)
		}
		cmds := newIntegrationCommands(t, conn, dir)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = executeCommand(cmds.Migrate, "up")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent up %d failed: %v", i, err)
		}
	}

	var applied int64
	err := db.Table("goose_db_version").Where("version_id = ?", 20260713000100).Count(&applied).Error
	if err != nil {
		t.Fatalf("count version rows: %v", err)
	}
	if applied != 1 {
		t.Fatalf("migration must be applied exactly once, got %d version rows", applied)
	}
}

// holdMigrationLock 在独立连接上持有与写类命令相同的迁移锁，返回释放函数.
func holdMigrationLock(t *testing.T, db *gorm.DB) func() {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	conn, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	locker := newMySQLSessionLocker(migration.CurrentDatabase(db), "goose_db_version", &migration.NopLogger{})
	if err := locker.SessionLock(context.Background(), conn); err != nil {
		_ = conn.Close()
		t.Fatalf("acquire migration lock: %v", err)
	}
	return func() {
		_ = locker.SessionUnlock(context.Background(), conn)
		_ = conn.Close()
	}
}

func TestIntegrationStatusAndPretendAreReadOnly(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)

	// 另一会话持锁期间执行读类命令：不获取锁则不会阻塞，短超时下也能成功.
	release := holdMigrationLock(t, db)
	defer release()

	cmds, err := NewCommands(db,
		WithMigrationDir(dir),
		WithTimeout(5*time.Second),
		WithLogger(&migration.NopLogger{}),
	)
	if err != nil {
		t.Fatalf("new commands: %v", err)
	}

	out, err := executeCommand(cmds.Migrate, "status")
	if err != nil {
		t.Fatalf("status while another session holds the lock: %v", err)
	}
	if !strings.Contains(out, "Current version: 0") || !strings.Contains(out, "pending") {
		t.Fatalf("fresh database status should report version 0 and pending migrations, got:\n%s", out)
	}

	if _, err := executeCommand(cmds.Migrate, "pretend"); err != nil {
		t.Fatalf("pretend while another session holds the lock: %v", err)
	}

	// 只读命令不得创建版本表.
	if db.Migrator().HasTable("goose_db_version") {
		t.Fatal("status/pretend must not create the version table")
	}
}

func TestIntegrationFreshWaitsForMigrationLock(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	cmds := newIntegrationCommands(t, db, dir)
	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}

	// 另一会话持有迁移锁期间，fresh 必须等待锁而不是直接删表；短超时下获取失败.
	release := holdMigrationLock(t, db)
	defer release()

	shortCmds, err := NewCommands(db,
		WithMigrationDir(dir),
		WithTimeout(3*time.Second),
		WithLogger(&migration.NopLogger{}),
	)
	if err != nil {
		t.Fatalf("new commands: %v", err)
	}
	if _, err := executeCommand(shortCmds.Migrate, "fresh", "--force"); err == nil {
		t.Fatal("fresh must fail while another session holds the migration lock")
	}
	if !db.Migrator().HasTable("users") {
		t.Fatal("fresh must not drop any table before acquiring the migration lock")
	}
}

func TestIntegrationFreshRequiresTwoConnections(t *testing.T) {
	db := openMySQLForIntegration(t)
	dsn := os.Getenv("MIGRATEX_MYSQL_DSN")
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	if _, err := executeCommand(newIntegrationCommands(t, db, dir).Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}

	// 连接池上限 1：持锁连接之外无法再取连接删表/迁移，必须快速失败而非等到超时.
	limited, err := gorm.Open(mysqldriver.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	limitedSQL, err := limited.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	limitedSQL.SetMaxOpenConns(1)

	cmds := newIntegrationCommands(t, limited, dir)
	start := time.Now()
	_, err = executeCommand(cmds.Migrate, "fresh", "--force")
	if !errors.Is(err, migration.ErrInvalidArgument) || !strings.Contains(err.Error(), "at least 2 connections") {
		t.Fatalf("expected fast ErrInvalidArgument about connection count, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("fresh must fail fast, took %s", elapsed)
	}
	if !db.Migrator().HasTable("users") {
		t.Fatal("fresh must not drop any table when refusing to run")
	}
}

func TestIntegrationFreshPreservesViews(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	writeIntegrationMigration(t, dir, "20260713000100_create_users_table.sql", integrationCreateUsers)
	cmds := newIntegrationCommands(t, db, dir)

	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := db.Exec("CREATE VIEW v_users AS SELECT id FROM users").Error; err != nil {
		t.Fatalf("create view: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Exec("DROP VIEW IF EXISTS v_users").Error
	})

	if _, err := executeCommand(cmds.Migrate, "fresh", "--force"); err != nil {
		t.Fatalf("fresh with a view present: %v", err)
	}

	if !db.Migrator().HasTable("users") {
		t.Fatal("fresh should re-apply migrations after dropping tables")
	}
	var views int64
	err := db.Table("information_schema.tables").
		Where("table_schema = ? AND table_name = 'v_users' AND table_type = 'VIEW'", migration.CurrentDatabase(db)).
		Count(&views).Error
	if err != nil {
		t.Fatalf("count views: %v", err)
	}
	if views != 1 {
		t.Fatal("fresh must not issue DROP TABLE against views")
	}
}

func TestIntegrationGeneratedMigrationRunsEndToEnd(t *testing.T) {
	db := openMySQLForIntegration(t)
	dir := t.TempDir()
	cmds, err := NewCommands(db,
		WithMigrationDir(dir),
		WithModelDir(filepath.Join(t.TempDir(), "models")),
		WithRepositoryDir(filepath.Join(t.TempDir(), "repository")),
		WithLogger(&migration.NopLogger{}),
	)
	if err != nil {
		t.Fatalf("new commands: %v", err)
	}

	// 生成器产出的迁移必须能被 goose 直接执行（create → add → up → 回滚）.
	if _, err := executeCommand(cmds.Make, "migration", "create_orders_table"); err != nil {
		t.Fatalf("make migration create: %v", err)
	}
	if _, err := executeCommand(cmds.Make, "migration",
		"--type", "VARCHAR(64)", "--not-null", "--default", "''",
		"--comment", "支付商户号", "--after", "id",
		"add_pay_mch_id_to_orders_table"); err != nil {
		t.Fatalf("make migration add: %v", err)
	}

	if _, err := executeCommand(cmds.Migrate, "lint"); err != nil {
		t.Fatalf("generated migrations should pass lint: %v", err)
	}
	if _, err := executeCommand(cmds.Migrate, "up"); err != nil {
		t.Fatalf("up on generated migrations: %v", err)
	}
	if !db.Migrator().HasTable("orders") || !db.Migrator().HasColumn("orders", "pay_mch_id") {
		t.Fatal("generated migrations should create orders table with pay_mch_id")
	}
	if _, err := executeCommand(cmds.Migrate, "reset"); err != nil {
		t.Fatalf("reset generated migrations: %v", err)
	}
	if db.Migrator().HasTable("orders") {
		t.Fatal("generated down migrations should drop the table")
	}
}
