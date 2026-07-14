package migration

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// migrationFilePattern 是迁移文件命名规则：<纯数字版本>_<名称>.sql.
var migrationFilePattern = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// versionTimestampLayout 是版本号的统一格式：14 位 UTC 时间戳.
// migratex 定位 Laravel 风格工程化封装，版本号从生成器产出、格式强约束，
// 不兼容 goose 原生的任意正整数版本.
const versionTimestampLayout = "20060102150405"

// LintSeverity 表示 lint 问题级别。
type LintSeverity string

const (
	LintSeverityError   LintSeverity = "error"
	LintSeverityWarning LintSeverity = "warning"
)

// LintIssue 表示一条 lint 结果。
type LintIssue struct {
	Severity LintSeverity
	Code     string
	Name     string
	Message  string
}

// LintReport 是 migration lint 的完整结果。
type LintReport struct {
	Issues []LintIssue
}

// ErrorCount 返回 error 级问题数量。
func (r LintReport) ErrorCount() int {
	count := 0
	for _, issue := range r.Issues {
		if issue.Severity == LintSeverityError {
			count++
		}
	}
	return count
}

// WarningCount 返回 warning 级问题数量。
func (r LintReport) WarningCount() int {
	count := 0
	for _, issue := range r.Issues {
		if issue.Severity == LintSeverityWarning {
			count++
		}
	}
	return count
}

// HasErrors 返回是否存在 error 级问题。
func (r LintReport) HasErrors() bool {
	return r.ErrorCount() > 0
}

// HasWarnings 返回是否存在 warning 级问题。
func (r LintReport) HasWarnings() bool {
	return r.WarningCount() > 0
}

// Lint 对迁移目录执行纯静态检查（不连接数据库，可在 CI 中运行）。
// 检查项：文件命名与版本号合法性、版本号重复、Up/Down 注解完整性、
// 空 Up（未完成迁移）、不支持的 StatementBegin/End 块、DDL 缺事务标注。
// 目录不存在视为没有迁移，返回空报告。
func Lint(dir string) (report LintReport, retErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LintReport{}, nil
		}
		return LintReport{}, fmt.Errorf("open migration dir %s: %w", dir, err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close migration dir %s: %w", dir, closeErr)
		}
	}()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return LintReport{}, fmt.Errorf("read migration dir %s: %w", dir, err)
	}

	report = LintReport{}
	versions := make(map[int64][]string)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		name := entry.Name()

		match := migrationFilePattern.FindStringSubmatch(name)
		if match == nil {
			report.Issues = append(report.Issues, LintIssue{
				Severity: LintSeverityError,
				Code:     "invalid_filename",
				Name:     name,
				Message:  "file name must match <numeric-version>_<name>.sql (e.g. 20260713153045_add_email_to_users_table.sql)",
			})
			continue
		}

		version, parseErr := strconv.ParseInt(match[1], 10, 64)
		if parseErr != nil || version <= 0 {
			report.Issues = append(report.Issues, LintIssue{
				Severity: LintSeverityError,
				Code:     "invalid_version",
				Name:     name,
				Message:  "version prefix must be a positive int64 (version 0 is reserved by goose)",
			})
			continue
		}
		versions[version] = append(versions[version], name)

		if _, timeErr := time.Parse(versionTimestampLayout, match[1]); timeErr != nil {
			report.Issues = append(report.Issues, LintIssue{
				Severity: LintSeverityError,
				Code:     "nonstandard_version",
				Name:     name,
				Message:  "version prefix must be a valid 14-digit UTC timestamp (20060102150405 format); rename the file to the generator convention",
			})
		}

		content, readErr := root.ReadFile(name)
		if readErr != nil {
			return LintReport{}, fmt.Errorf("read migration file %s: %w", name, readErr)
		}
		report.Issues = append(report.Issues, lintFileContent(name, string(content))...)
	}

	for version, names := range versions {
		if len(names) < 2 {
			continue
		}
		slices.Sort(names)
		report.Issues = append(report.Issues, LintIssue{
			Severity: LintSeverityError,
			Code:     "duplicate_version",
			Name:     strings.Join(names, ", "),
			Message:  fmt.Sprintf("multiple migrations share version %d; goose requires unique versions", version),
		})
	}

	sortLintIssues(report.Issues)
	return report, nil
}

// lintFileContent 检查单个迁移文件内容。
func lintFileContent(name, content string) []LintIssue {
	var issues []LintIssue
	parsed := parseGooseFile(content)

	if strings.Contains(content, "+goose StatementBegin") || strings.Contains(content, "+goose StatementEnd") {
		issues = append(issues, LintIssue{
			Severity: LintSeverityError,
			Code:     "statement_block_not_supported",
			Name:     name,
			Message:  "StatementBegin/StatementEnd blocks are not supported; split the migration into independently parsable statements",
		})
	}

	switch {
	case !parsed.hasUp:
		issues = append(issues, LintIssue{
			Severity: LintSeverityError,
			Code:     "missing_up",
			Name:     name,
			Message:  "missing '-- +goose Up' annotation",
		})
	case len(parsed.upLines) == 0:
		issues = append(issues, LintIssue{
			Severity: LintSeverityError,
			Code:     "empty_up",
			Name:     name,
			Message:  "Up section has no SQL statements; fill in the migration before running migrate up",
		})
	}

	switch {
	case !parsed.hasDown:
		issues = append(issues, LintIssue{
			Severity: LintSeverityError,
			Code:     "missing_down",
			Name:     name,
			Message:  "missing '-- +goose Down' annotation; every migration must declare its rollback section",
		})
	case len(parsed.downLines) == 0:
		issues = append(issues, LintIssue{
			Severity: LintSeverityError,
			Code:     "empty_down",
			Name:     name,
			Message:  "Down section has no SQL statements; goose treats an empty Down as a successful rollback and deletes the version record, causing schema drift",
		})
	}

	if !parsed.noTransaction && containsDDL(slices.Concat(parsed.upLines, parsed.downLines)) {
		issues = append(issues, LintIssue{
			Severity: LintSeverityWarning,
			Code:     "missing_no_transaction",
			Name:     name,
			Message:  "file contains DDL but lacks '-- +goose NO TRANSACTION'; MySQL DDL commits implicitly, the transaction wrapper is misleading",
		})
	}

	return issues
}

// gooseFile 是迁移文件的注解解析结果。
type gooseFile struct {
	hasUp         bool
	hasDown       bool
	noTransaction bool
	upLines       []string
	downLines     []string
}

// parseGooseFile 按行解析 goose 注解与各区段的 SQL 内容（忽略注释与空行）。
func parseGooseFile(content string) gooseFile {
	var parsed gooseFile
	const (
		sectionHead = iota
		sectionUp
		sectionDown
	)
	section := sectionHead

	for line := range strings.Lines(content) {
		trimmed := strings.TrimSpace(line)
		if annotation, ok := strings.CutPrefix(trimmed, "--"); ok {
			switch normalized := strings.TrimSpace(annotation); {
			case strings.EqualFold(normalized, "+goose Up"):
				parsed.hasUp = true
				section = sectionUp
			case strings.EqualFold(normalized, "+goose Down"):
				parsed.hasDown = true
				section = sectionDown
			case strings.EqualFold(normalized, "+goose NO TRANSACTION"):
				parsed.noTransaction = true
			}
			continue
		}
		if trimmed == "" {
			continue
		}
		switch section {
		case sectionUp:
			parsed.upLines = append(parsed.upLines, trimmed)
		case sectionDown:
			parsed.downLines = append(parsed.downLines, trimmed)
		}
	}
	return parsed
}

// ddlKeywords 是需要事务标注检查的 DDL 起始关键字。
var ddlKeywords = []string{"CREATE", "ALTER", "DROP", "RENAME", "TRUNCATE"}

// containsDDL 判断 SQL 行中是否存在以 DDL 关键字开头的语句。
func containsDDL(lines []string) bool {
	for _, line := range lines {
		upper := strings.ToUpper(line)
		for _, keyword := range ddlKeywords {
			if strings.HasPrefix(upper, keyword+" ") {
				return true
			}
		}
	}
	return false
}

func sortLintIssues(issues []LintIssue) {
	weight := func(severity LintSeverity) int {
		switch severity {
		case LintSeverityError:
			return 0
		case LintSeverityWarning:
			return 1
		default:
			return 2
		}
	}

	slices.SortFunc(issues, func(a, b LintIssue) int {
		if aw, bw := weight(a.Severity), weight(b.Severity); aw != bw {
			return aw - bw
		}
		if cmp := strings.Compare(a.Name, b.Name); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Code, b.Code)
	})
}
