package migration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkLintFileContent(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if issues := lintFileContent("20260713000100_add_email_to_users_table.sql", validMySQLDDL); len(issues) != 0 {
			b.Fatalf("unexpected issues: %v", issues)
		}
	}
}

func BenchmarkLintDir(b *testing.B) {
	dir := b.TempDir()
	for i := range 50 {
		name := fmt.Sprintf("2026071300%04d_add_col%d_to_users_table.sql", i+1, i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(validMySQLDDL), 0o644); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportAllocs()
	for b.Loop() {
		report, err := Lint(dir)
		if err != nil {
			b.Fatal(err)
		}
		if len(report.Issues) != 0 {
			b.Fatalf("unexpected issues: %v", report.Issues)
		}
	}
}
