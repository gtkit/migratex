package make

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gtkit/migratex/console"
	"github.com/gtkit/stringx"
	"github.com/spf13/cobra"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func newDDLCommand(base Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ddl [model ...]",
		Short: "Generate strict create table DDL for registered GORM models",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMakeDDL(cmd, args, base)
		},
	}
	cmd.Flags().Bool("all", false, "Generate DDL for all registered models")
	cmd.Flags().Bool("force", false, "Overwrite existing DDL files")
	cmd.AddCommand(newDDLDiffCommand(base))
	return cmd
}

func runMakeDDL(cmd *cobra.Command, args []string, base Config) error {
	cfg := resolveConfig(cmd, base)
	if cfg.DB == nil {
		return fmt.Errorf("make ddl requires a database connection; pass a valid *gorm.DB to migrate.NewCommands")
	}
	if len(cfg.DDLModels) == 0 {
		return fmt.Errorf("no DDL models registered; use migrate.WithDDLModels(...) when building commands")
	}

	all, err := cmd.Flags().GetBool("all")
	if err != nil {
		return err
	}
	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		return err
	}

	targets, err := resolveDDLTargets(cfg.DB, cfg.DDLModels, args, all)
	if err != nil {
		return err
	}

	mode := writeFailIfExists
	if force {
		mode = writeOverwrite
	}

	for _, target := range targets {
		sql, err := GenerateCreateTableDDL(cfg.DB, target.Value)
		if err != nil {
			return fmt.Errorf("generate ddl for %s: %w", target.StructName, err)
		}

		filePath := ddlFilePath(cfg, target.TableName)
		if err := writeGeneratedFile(filePath, []byte(sql), mode); err != nil {
			return err
		}
		console.Success(fmt.Sprintf("[%s] generated for %s (%s).", filepath.Clean(filePath), target.StructName, target.TableName))
	}

	return nil
}

// GenerateCreateTableDDL 基于 GORM dry-run 输出严格的建表 SQL。
func GenerateCreateTableDDL(db *gorm.DB, model any) (string, error) {
	if db == nil {
		return "", fmt.Errorf("database connection is required")
	}
	if model == nil {
		return "", fmt.Errorf("model is required")
	}

	capture := &ddlCaptureLogger{seen: make(map[string]struct{})}
	dryRunDB := db.Session(&gorm.Session{
		DryRun: true,
		Logger: capture,
	})

	if err := dryRunDB.Migrator().CreateTable(model); err != nil {
		return "", err
	}
	if len(capture.statements) == 0 {
		return "", fmt.Errorf("gorm did not emit any ddl statements")
	}

	return strings.Join(capture.statements, "\n\n"), nil
}

type ddlCaptureLogger struct {
	statements []string
	seen       map[string]struct{}
}

func (l *ddlCaptureLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface {
	return l
}

func (l *ddlCaptureLogger) Info(context.Context, string, ...interface{})  {}
func (l *ddlCaptureLogger) Warn(context.Context, string, ...interface{})  {}
func (l *ddlCaptureLogger) Error(context.Context, string, ...interface{}) {}

func (l *ddlCaptureLogger) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	sql = normalizeDDLStatement(sql)
	if sql == "" {
		return
	}
	if _, exists := l.seen[sql]; exists {
		return
	}
	l.seen[sql] = struct{}{}
	l.statements = append(l.statements, sql)
}

func normalizeDDLStatement(sql string) string {
	sql = strings.TrimSpace(sql)
	if sql == "" {
		return ""
	}

	upper := strings.ToUpper(sql)
	validPrefixes := []string{
		"CREATE ",
		"ALTER ",
		"COMMENT ",
	}
	if !slices.ContainsFunc(validPrefixes, func(prefix string) bool {
		return strings.HasPrefix(upper, prefix)
	}) {
		return ""
	}

	if !strings.HasSuffix(sql, ";") {
		sql += ";"
	}
	return formatCreateTableDDL(sql)
}

// formatCreateTableDDL 把单行 CREATE TABLE 语句的列/约束按顶层逗号拆成多行并缩进两空格，
// 使建表 DDL 结构清晰、可读。仅调整排版，不改动任何 SQL 语义；语句不是 CREATE TABLE、
// 括号不成对或只有单列时原样返回，绝不产出无法解析的 SQL。
func formatCreateTableDDL(sql string) string {
	if !strings.HasPrefix(strings.ToUpper(sql), "CREATE TABLE") {
		return sql
	}
	open, closeIdx := outerParenSpan(sql)
	if open < 0 || closeIdx < 0 {
		return sql
	}
	items := splitTopLevelCommas(sql[open+1 : closeIdx])
	if len(items) <= 1 {
		return sql
	}

	var b strings.Builder
	b.WriteString(strings.TrimRight(sql[:open], " "))
	b.WriteString(" (\n")
	for i, item := range items {
		b.WriteString("  ")
		b.WriteString(strings.TrimSpace(item))
		if i < len(items)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteByte(')')
	b.WriteString(sql[closeIdx+1:])
	return b.String()
}

// outerParenSpan 返回最外层一对括号的下标（开、闭）。跳过反引号/引号内容，
// 括号不成对时闭括号返回 -1。
func outerParenSpan(s string) (open, closeIdx int) {
	open, closeIdx = -1, -1
	depth := 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '`', '\'', '"':
			i = skipQuoted(s, i)
			continue
		case '(':
			if depth == 0 {
				open = i
			}
			depth++
		case ')':
			depth--
			if depth == 0 {
				return open, i
			}
		}
		i++
	}
	return open, closeIdx
}

// splitTopLevelCommas 按嵌套深度为 0 的逗号切分，保留 datetime(3)、DECIMAL(10,2)、
// PRIMARY KEY(...) 等括号内逗号不被拆开；跳过反引号/引号内容。
func splitTopLevelCommas(s string) []string {
	var items []string
	depth, start := 0, 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '`', '\'', '"':
			i = skipQuoted(s, i)
			continue
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				items = append(items, s[start:i])
				start = i + 1
			}
		}
		i++
	}
	return append(items, s[start:])
}

// skipQuoted 从引号起始位置 i（s[i] 为反引号、单引号或双引号）跳到闭合引号之后的
// 下一个下标：反引号内按双写转义，单/双引号内按反斜杠转义与双写转义处理；未闭合时返回串尾。
func skipQuoted(s string, i int) int {
	quote := s[i]
	for i++; i < len(s); i++ {
		c := s[i]
		if quote != '`' && c == '\\' {
			i++ // 跳过被转义字符
			continue
		}
		if c == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i++ // 双写转义，跳过成对引号
				continue
			}
			return i + 1
		}
	}
	return i
}

type ddlTarget struct {
	Aliases    []string
	StructName string
	TableName  string
	Value      any
}

func resolveDDLTargets(db *gorm.DB, models []any, names []string, all bool) ([]ddlTarget, error) {
	targets, err := buildDDLTargets(db, models)
	if err != nil {
		return nil, err
	}

	if all {
		return targets, nil
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("please specify at least one model name, or use --all")
	}

	lookup := make(map[string]ddlTarget, len(targets))
	for _, target := range targets {
		for _, alias := range target.Aliases {
			lookup[alias] = target
		}
	}

	selected := make([]ddlTarget, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		key := normalizeDDLName(name)
		target, ok := lookup[key]
		if !ok {
			return nil, fmt.Errorf("model %q is not registered for DDL generation", name)
		}
		identity := target.StructName + ":" + target.TableName
		if _, ok := seen[identity]; ok {
			continue
		}
		seen[identity] = struct{}{}
		selected = append(selected, target)
	}

	slices.SortFunc(selected, func(a, b ddlTarget) int {
		return strings.Compare(a.TableName, b.TableName)
	})
	return selected, nil
}

func buildDDLTargets(db *gorm.DB, models []any) ([]ddlTarget, error) {
	targets := make([]ddlTarget, 0, len(models))
	for _, model := range models {
		if model == nil {
			continue
		}

		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			return nil, fmt.Errorf("parse ddl model: %w", err)
		}

		structName := stmt.Schema.Name
		tableName := stmt.Schema.Table
		aliases := []string{
			normalizeDDLName(structName),
			normalizeDDLName(stringx.ToSnake(structName)),
			normalizeDDLName(tableName),
			normalizeDDLName(stringx.Singular(tableName)),
		}

		targets = append(targets, ddlTarget{
			Aliases:    compactStrings(aliases),
			StructName: structName,
			TableName:  tableName,
			Value:      model,
		})
	}

	slices.SortFunc(targets, func(a, b ddlTarget) int {
		return strings.Compare(a.TableName, b.TableName)
	})
	return targets, nil
}

func normalizeDDLName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "-", "_")
	name = strings.ReplaceAll(name, " ", "_")
	return strings.ToLower(name)
}

func compactStrings(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}
