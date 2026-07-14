package migration

import (
	"context"
	"os"
	"testing"

	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openSQLiteForTest(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	return db
}

func TestDetectDBType(t *testing.T) {
	if got := DetectDBType(openSQLiteForTest(t)); got != DBTypeSQLite {
		t.Fatalf("expected sqlite, got %s", got)
	}
}

func TestCurrentDatabaseDoesNotPanic(t *testing.T) {
	// 各方言返回值不同（sqlite 通常为空），这里只保证调用安全.
	_ = CurrentDatabase(openSQLiteForTest(t))
}

// TestDeleteAllTablesMySQL 覆盖 fresh 依赖的 MySQL 删表路径（同连接外键开关 + 原生 DROP）.
// ⚠️ 会清空 MIGRATEX_MYSQL_DSN 指向的库，必须使用专用测试库；未设置时跳过.
func TestDeleteAllTablesMySQL(t *testing.T) {
	dsn := os.Getenv("MIGRATEX_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MIGRATEX_MYSQL_DSN to run MySQL integration tests (the target database will be WIPED)")
	}
	db, err := gorm.Open(mysqldriver.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}

	// 带外键依赖的两张表，验证 foreign_key_checks 关闭后可无序删除.
	if err := db.Exec("CREATE TABLE parents (id BIGINT PRIMARY KEY)").Error; err != nil {
		t.Fatalf("create parents: %v", err)
	}
	if err := db.Exec("CREATE TABLE children (id BIGINT PRIMARY KEY, parent_id BIGINT, FOREIGN KEY (parent_id) REFERENCES parents(id))").Error; err != nil {
		t.Fatalf("create children: %v", err)
	}

	if err := DeleteAllTables(context.Background(), db); err != nil {
		t.Fatalf("delete all tables: %v", err)
	}
	for _, table := range []string{"parents", "children"} {
		if db.Migrator().HasTable(table) {
			t.Fatalf("table %s should be dropped", table)
		}
	}
}

func TestDeleteAllTablesSQLite(t *testing.T) {
	db := openSQLiteForTest(t)
	if err := db.Exec("CREATE TABLE users (id INTEGER PRIMARY KEY)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := db.Exec("CREATE TABLE orders (id INTEGER PRIMARY KEY)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}

	if err := DeleteAllTables(context.Background(), db); err != nil {
		t.Fatalf("delete all tables: %v", err)
	}

	for _, table := range []string{"users", "orders"} {
		if db.Migrator().HasTable(table) {
			t.Fatalf("table %s should be dropped", table)
		}
	}
}
