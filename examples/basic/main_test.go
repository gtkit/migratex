package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func openFakeMySQL(t *testing.T) *gorm.DB {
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
	db, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      conn,
		SkipInitializeWithVersion: true,
	}), silent)
	if err != nil {
		t.Fatalf("open fake mysql: %v", err)
	}
	return db
}

func TestRunRequiresDSN(t *testing.T) {
	t.Setenv("APP_MYSQL_DSN", "")
	if err := run(); err == nil || err.Error() != "APP_MYSQL_DSN is required" {
		t.Fatalf("expected missing DSN error, got %v", err)
	}
}

func TestNewRootBuildsAndRunsStaticLint(t *testing.T) {
	root, err := newRoot(openFakeMySQL(t))
	if err != nil {
		t.Fatalf("new root: %v", err)
	}
	buf := &bytes.Buffer{}
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs([]string{"migrate", "lint"})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute static lint: %v", err)
	}
	if root.Name() != "shop" || root.CommandPath() != "shop" {
		t.Fatalf("unexpected root command: %q", root.CommandPath())
	}
	if !bytes.Contains(buf.Bytes(), []byte("Migration lint passed")) {
		t.Fatalf("unexpected lint output: %q", buf.String())
	}
}

func TestNewApplication(t *testing.T) {
	t.Run("wraps database open error", func(t *testing.T) {
		_, err := newApplication("dsn", func(string) (*gorm.DB, error) {
			return nil, errors.New("database unavailable")
		})
		if err == nil || err.Error() != "open database: database unavailable" {
			t.Fatalf("unexpected database open error: %v", err)
		}
	})

	t.Run("wraps command creation error", func(t *testing.T) {
		_, err := newApplication("dsn", func(string) (*gorm.DB, error) {
			return nil, nil
		})
		if err == nil || !strings.Contains(err.Error(), "database connection is required") {
			t.Fatalf("unexpected command creation error: %v", err)
		}
	})

	t.Run("builds command tree", func(t *testing.T) {
		root, err := newApplication("dsn", func(string) (*gorm.DB, error) {
			return openFakeMySQL(t), nil
		})
		if err != nil || root.Name() != "shop" {
			t.Fatalf("unexpected application root: root=%v err=%v", root, err)
		}
	})
}
