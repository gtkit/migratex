package migration_test

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/gtkit/migratex/migration"
)

// ExampleLint 展示如何对迁移目录执行静态检查.
func ExampleLint() {
	dir, err := os.MkdirTemp("", "migratex-lint")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	content := `-- +goose NO TRANSACTION

-- +goose Up
ALTER TABLE users ADD COLUMN email VARCHAR(128);

-- +goose Down
ALTER TABLE users DROP COLUMN email;
`
	if err := os.WriteFile(filepath.Join(dir, "20260713000100_add_email_to_users_table.sql"), []byte(content), 0o644); err != nil {
		log.Fatal(err)
	}

	report, err := migration.Lint(dir)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(report.Issues), report.HasErrors())
	// Output: 0 false
}

// ExampleLintReport 展示 lint 结果的计数与判定方法.
func ExampleLintReport() {
	report := migration.LintReport{Issues: []migration.LintIssue{
		{Severity: migration.LintSeverityError, Code: "empty_up", Name: "20260713000100_update_users_table.sql", Message: "Up section has no SQL statements"},
		{Severity: migration.LintSeverityWarning, Code: "missing_no_transaction", Name: "20260713000200_add_email_to_users_table.sql", Message: "file contains DDL but lacks NO TRANSACTION"},
	}}
	fmt.Println(report.ErrorCount(), report.WarningCount(), report.HasErrors(), report.HasWarnings())
	// Output: 1 1 true true
}
