package migration

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeMigrationForTest(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func issueCodes(report LintReport) []string {
	codes := make([]string, 0, len(report.Issues))
	for _, issue := range report.Issues {
		codes = append(codes, issue.Code)
	}
	return codes
}

func assertHasCode(t *testing.T, report LintReport, code string) {
	t.Helper()
	if !slices.Contains(issueCodes(report), code) {
		t.Fatalf("expected issue code %q, got %v", code, issueCodes(report))
	}
}

const validMySQLDDL = `-- +goose NO TRANSACTION

-- +goose Up
ALTER TABLE users ADD COLUMN email VARCHAR(128) NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE users DROP COLUMN email;
`

func TestLintValidFileHasNoIssues(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_add_email_to_users_table.sql", validMySQLDDL)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("expected no issues, got %v", report.Issues)
	}
}

func TestLintMissingDirReturnsEmptyReport(t *testing.T) {
	report, err := Lint(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("missing dir should not error, got %v", err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("expected empty report, got %v", report.Issues)
	}
}

func TestLintIgnoresNonSQLFiles(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "README.md", "# not a migration")
	writeMigrationForTest(t, dir, "helper.go", "package migrations")

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("non-sql files must be ignored, got %v", report.Issues)
	}
}

func TestLintInvalidFilename(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "add_email_to_users_table.sql", validMySQLDDL)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "invalid_filename")
	if !report.HasErrors() {
		t.Fatal("invalid filename must be an error")
	}
}

func TestLintVersionZeroIsInvalid(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "0_init.sql", validMySQLDDL)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "invalid_version")
}

func TestLintDuplicateVersion(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_a_table.sql", validMySQLDDL)
	writeMigrationForTest(t, dir, "20260713000100_b_table.sql", validMySQLDDL)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "duplicate_version")
}

func TestLintDuplicateVersionWithLeadingZeros(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "100_a_table.sql", validMySQLDDL)
	writeMigrationForTest(t, dir, "0100_b_table.sql", validMySQLDDL)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "duplicate_version")
}

func TestLintMissingUpAnnotation(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_x_table.sql", "SELECT 1;\n")

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "missing_up")
	assertHasCode(t, report, "missing_down")
}

func TestLintEmptyUpIsError(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_update_users_table.sql", `-- +goose NO TRANSACTION

-- +goose Up

-- +goose Down
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "empty_up")
	if slices.Contains(issueCodes(report), "missing_up") {
		t.Fatal("empty up must not be reported as missing_up")
	}
}

func TestLintMissingDownAnnotation(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_x_table.sql", `-- +goose NO TRANSACTION

-- +goose Up
ALTER TABLE users ADD COLUMN email VARCHAR(128);
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "missing_down")
}

func TestLintStatementBlockNotSupported(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_x_table.sql", `-- +goose NO TRANSACTION

-- +goose Up
-- +goose StatementBegin
CREATE TRIGGER trg BEFORE INSERT ON users FOR EACH ROW BEGIN SET NEW.name = ''; END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER trg;
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "statement_block_not_supported")
}

func TestLintDDLWithoutNoTransactionWarns(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_x_table.sql", `-- +goose Up
ALTER TABLE users ADD COLUMN email VARCHAR(128);

-- +goose Down
ALTER TABLE users DROP COLUMN email;
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "missing_no_transaction")
	if report.HasErrors() {
		t.Fatalf("missing NO TRANSACTION must be a warning, got errors: %v", report.Issues)
	}
	if !report.HasWarnings() {
		t.Fatal("expected warning for DDL without NO TRANSACTION")
	}
}

func TestLintDMLWithoutNoTransactionDoesNotWarn(t *testing.T) {
	dir := t.TempDir()
	writeMigrationForTest(t, dir, "20260713000100_backfill_users_table.sql", `-- +goose Up
UPDATE users SET status = 'active' WHERE status = '';

-- +goose Down
UPDATE users SET status = '' WHERE status = 'active';
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("DML without NO TRANSACTION should be clean, got %v", report.Issues)
	}
}

func TestLintReportCountsAndOrdering(t *testing.T) {
	dir := t.TempDir()
	// error：空 Up + 空 Down；warning：DDL 缺 NO TRANSACTION.
	writeMigrationForTest(t, dir, "20260713000100_update_users_table.sql", "-- +goose Up\n\n-- +goose Down\n")
	writeMigrationForTest(t, dir, "20260713000200_add_email_to_users_table.sql", `-- +goose Up
ALTER TABLE users ADD COLUMN email VARCHAR(128);
-- +goose Down
ALTER TABLE users DROP COLUMN email;
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if report.ErrorCount() != 2 || report.WarningCount() != 1 {
		t.Fatalf("expected 2 errors + 1 warning, got %d/%d: %v", report.ErrorCount(), report.WarningCount(), report.Issues)
	}
	if report.Issues[0].Severity != LintSeverityError {
		t.Fatalf("errors must sort before warnings, got %v", report.Issues)
	}
}

func TestLintEmptyDownIsError(t *testing.T) {
	dir := t.TempDir()
	// Down 注解存在但只有注释指引——drop 骨架未补全的形态.
	writeMigrationForTest(t, dir, "20260713000100_drop_users_table.sql", `-- +goose NO TRANSACTION

-- +goose Up
DROP TABLE users;

-- +goose Down
-- 在此填写完整的 CREATE TABLE 语句以支持回滚。
`)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	assertHasCode(t, report, "empty_down")
	if slices.Contains(issueCodes(report), "missing_down") {
		t.Fatal("empty down must not be reported as missing_down")
	}
	if !report.HasErrors() {
		t.Fatal("empty down must be an error")
	}
}

func TestLintNonstandardVersionIsError(t *testing.T) {
	dir := t.TempDir()
	// 非 14 位、以及 14 位但非法日期时间的版本前缀都必须报 error.
	writeMigrationForTest(t, dir, "123_init_table.sql", validMySQLDDL)
	writeMigrationForTest(t, dir, "20269999999999_bad_table.sql", validMySQLDDL)

	report, err := Lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	count := 0
	for _, issue := range report.Issues {
		if issue.Code != "nonstandard_version" {
			continue
		}
		count++
		if issue.Severity != LintSeverityError {
			t.Fatalf("nonstandard_version must be an error, got %s", issue.Severity)
		}
	}
	if count != 2 {
		t.Fatalf("expected nonstandard_version for both files, got %d: %v", count, report.Issues)
	}
}

func TestParseGooseFileSections(t *testing.T) {
	parsed := parseGooseFile(validMySQLDDL)
	if !parsed.hasUp || !parsed.hasDown || !parsed.noTransaction {
		t.Fatalf("annotation parsing failed: %+v", parsed)
	}
	if len(parsed.upLines) != 1 || len(parsed.downLines) != 1 {
		t.Fatalf("expected 1 up + 1 down statement line, got %+v", parsed)
	}
}
