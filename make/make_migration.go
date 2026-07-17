package make

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gtkit/migratex/console"
	"github.com/gtkit/migratex/file"
	"github.com/spf13/cobra"
	"gorm.io/gorm"
)

func newMigrationCommand(base Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migration",
		Short: "Create a migration file, example: make migration add_users_table",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMakeMigration(cmd, args, base)
		},
	}

	// add_* 迁移生成原生 SQL，列定义必须在生成时给全：--type 必填。
	cmd.Flags().String("type", "", "For add_* migrations (required): SQL column type, e.g. 'VARCHAR(64)'")
	cmd.Flags().Bool("not-null", false, "For add_* migrations: mark the new column NOT NULL")
	cmd.Flags().String("default", "", `For add_* migrations: SQL default expression, injected verbatim (quote strings, e.g. --default "''")`)
	cmd.Flags().String("comment", "", "For add_* migrations: column comment")
	cmd.Flags().String("after", "", "For add_* migrations: place the new column AFTER this column")
	cmd.Flags().Bool("from-model", false, "For create_*_table migrations: generate fixed SQL from a registered GORM model")

	return cmd
}

func runMakeMigration(cmd *cobra.Command, args []string, base Config) error {
	cfg := resolveConfig(cmd, base)
	action, objectName, tableName, columnName, err := parseMigrationName(args[0])
	if err != nil {
		return err
	}

	fromModel, err := cmd.Flags().GetBool("from-model")
	if err != nil {
		return err
	}
	if fromModel && action != "create" {
		return fmt.Errorf("--from-model is only valid for create_*_table migrations")
	}

	// create_*（非 --from-model）会生成含导入路径的 model/repository 脚手架，落盘前先校验
	// module path；其余动作（add/drop/update、create --from-model）只产出 SQL，无此依赖.
	if action == "create" && !fromModel {
		if err := requireModulePath(cfg); err != nil {
			return err
		}
	}

	addOpts, err := parseAddColumnFlags(cmd, action)
	if err != nil {
		return err
	}

	modelMigrationSQL := ""
	if fromModel {
		modelMigrationSQL, err = generateModelCreateMigrationSQL(cfg, tableName)
		if err != nil {
			return err
		}
	}

	// 全部纯校验先行（版本合法性与递增、SQL 组装、目标路径冲突），
	// 通过之前不写任何文件，避免 create_* 校验失败留下孤儿脚手架.
	version, err := nextMigrationVersion(cfg.MigrationDir, time.Now().UTC())
	if err != nil {
		return err
	}

	extra := map[string]string{}
	if action == "add" {
		sql, err := addOpts.buildSQL(tableName, columnName)
		if err != nil {
			return err
		}
		extra["{{AddColumnSQL}}"] = sql
	}

	fileName := version + "_" + args[0]
	filePath := migrationFilePath(cfg, fileName)
	if file.Exists(filePath) {
		return fmt.Errorf("%s already exists", filePath)
	}

	model := enrichModel(cfg, makeModelFromString(cfg.ProjectName, action, tableName, columnName))

	// 写入阶段：脚手架全部 writeSkipIfExists（幂等），迁移写入失败后修复重跑可自愈.
	if action == "create" && !fromModel {
		if err := generateModelScaffold(cfg, model); err != nil {
			return err
		}
	}
	if fromModel {
		if err := writeGeneratedFile(filePath, []byte(modelMigrationSQL), writeFailIfExists); err != nil {
			return err
		}
		console.Success("Migration file created from the registered GORM model. After reviewing it, run `migrate up`.")
		return nil
	}
	if err := createFileFromStub(filePath, migrationStubName(action, objectName), model, writeFailIfExists, extra); err != nil {
		return err
	}

	console.Success("Migration file created. After reviewing it, run `migrate up`.")
	return nil
}

func generateModelCreateMigrationSQL(cfg Config, tableName string) (string, error) {
	if cfg.DB == nil {
		return "", fmt.Errorf("--from-model requires a database connection; pass a valid *gorm.DB to migrate.NewCommands")
	}
	if len(cfg.DDLModels) == 0 {
		return "", fmt.Errorf("--from-model requires registered DDL models; use migrate.WithDDLModels(...)")
	}

	targets, err := buildDDLTargets(cfg.DB, cfg.DDLModels)
	if err != nil {
		return "", err
	}

	matches := make([]ddlTarget, 0, 1)
	for _, target := range targets {
		if target.TableName == tableName {
			matches = append(matches, target)
		}
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no registered GORM model matches table %q", tableName)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("multiple registered GORM models match table %q", tableName)
	}

	upSQL, err := GenerateCreateTableDDL(cfg.DB, matches[0].Value)
	if err != nil {
		return "", fmt.Errorf("generate create table SQL for %s: %w", tableName, err)
	}

	quotedTable := (&gorm.Statement{DB: cfg.DB}).Quote(tableName)
	return strings.Join([]string{
		"-- +goose NO TRANSACTION",
		"",
		"-- +goose Up",
		upSQL,
		"",
		"-- +goose Down",
		"DROP TABLE " + quotedTable + ";",
		"",
	}, "\n"), nil
}

// migrationVersionPattern 匹配迁移文件名的纯数字版本前缀。
var migrationVersionPattern = regexp.MustCompile(`^(\d+)_.+\.sql$`)

// versionTimestampLayout 是版本号的统一格式：14 位 UTC 时间戳（与 lint 的强校验一致）。
const versionTimestampLayout = "20060102150405"

// nextMigrationVersion 生成严格大于目录现有最大版本、且恒为合法 14 位 UTC 时间戳的版本号。
// goose 按文件名第一个下划线前的数字解析版本；同秒生成或时钟回拨时取现有最大版本的
// 下一秒（数字 +1 在秒位 59 时会产出非法时间戳）；目录中存在任何非法版本文件时无法
// 保证单调纪律，拒绝生成。
func nextMigrationVersion(dir string, now time.Time) (string, error) {
	// 版本是秒精度：先截断纳秒，否则同秒冲突时 now.After(maxTime) 恒为真，不会进位.
	now = now.Truncate(time.Second)
	maxTime, err := maxExistingVersionTime(dir)
	if err != nil {
		return "", err
	}
	if !now.After(maxTime) {
		now = maxTime.Add(time.Second)
	}
	return now.Format(versionTimestampLayout), nil
}

// maxExistingVersionTime 扫描目录中全部 .sql 迁移文件，对每个文件执行与 lint 一致的
// 版本合法性校验（<14 位合法 UTC 时间戳>_<名称>.sql）；任何存量文件非法即返回错误，
// 生成器不在会被 lint 拦死的目录上继续堆文件。目录不存在或无迁移返回零值时间。
func maxExistingVersionTime(dir string) (time.Time, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("read migration dir %s: %w", dir, err)
	}
	var maxTime time.Time
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		match := migrationVersionPattern.FindStringSubmatch(entry.Name())
		if match == nil {
			return time.Time{}, fmt.Errorf(
				"existing migration %s does not match <version>_<name>.sql; rename it before generating new migrations",
				entry.Name(),
			)
		}
		ts, parseErr := time.Parse(versionTimestampLayout, match[1])
		if parseErr != nil {
			return time.Time{}, fmt.Errorf(
				"existing migration %s has an invalid version prefix (want a 14-digit %s UTC timestamp); rename it before generating new migrations",
				entry.Name(), versionTimestampLayout,
			)
		}
		if ts.After(maxTime) {
			maxTime = ts
		}
	}
	return maxTime, nil
}

// addColumnOptions 描述 add_* 迁移的列定义参数。
type addColumnOptions struct {
	columnType string
	notNull    bool
	defaultVal string
	hasDefault bool
	comment    string
	after      string
}

func parseAddColumnFlags(cmd *cobra.Command, action string) (addColumnOptions, error) {
	opts := addColumnOptions{
		columnType: strings.TrimSpace(readStringFlag(cmd, "type")),
		defaultVal: strings.TrimSpace(readStringFlag(cmd, "default")),
		comment:    strings.TrimSpace(readStringFlag(cmd, "comment")),
		after:      strings.TrimSpace(readStringFlag(cmd, "after")),
	}
	notNull, err := cmd.Flags().GetBool("not-null")
	if err != nil {
		return addColumnOptions{}, err
	}
	opts.notNull = notNull
	opts.hasDefault = cmd.Flags().Changed("default")

	if action != "add" {
		if opts.columnType != "" || opts.notNull || opts.hasDefault || opts.comment != "" || opts.after != "" {
			return addColumnOptions{}, fmt.Errorf("--type/--not-null/--default/--comment/--after are only valid for add_* migrations, got action %q", action)
		}
		return opts, nil
	}

	if opts.columnType == "" {
		return addColumnOptions{}, fmt.Errorf("add_* migrations require --type (e.g. --type 'VARCHAR(64)'); refusing to generate an incomplete migration")
	}
	if opts.hasDefault && opts.defaultVal == "" {
		return addColumnOptions{}, fmt.Errorf(`--default requires a SQL expression; for an empty string default use --default "''"`)
	}
	return opts, nil
}

var sqlIdentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildSQL 组装完整可执行的 MySQL ADD COLUMN 语句（迁移引擎当前仅支持 MySQL）。
func (o addColumnOptions) buildSQL(tableName, columnName string) (string, error) {
	for _, ident := range []string{tableName, columnName} {
		if !sqlIdentPattern.MatchString(ident) {
			return "", fmt.Errorf("invalid SQL identifier %q parsed from migration name", ident)
		}
	}
	if o.after != "" && !sqlIdentPattern.MatchString(o.after) {
		return "", fmt.Errorf("invalid SQL identifier %q for --after", o.after)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "ALTER TABLE `%s` ADD COLUMN `%s` %s", tableName, columnName, o.columnType)
	if o.notNull {
		b.WriteString(" NOT NULL")
	}
	if o.hasDefault {
		b.WriteString(" DEFAULT ")
		b.WriteString(o.defaultVal)
	}
	if o.comment != "" {
		fmt.Fprintf(&b, " COMMENT '%s'", escapeSQLString(o.comment))
	}
	if o.after != "" {
		fmt.Fprintf(&b, " AFTER `%s`", o.after)
	}
	return b.String(), nil
}

// escapeSQLString 转义单引号字符串字面量内容（MySQL COMMENT 用）。
func escapeSQLString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, "'", "''")
}

func parseMigrationName(arg string) (action, objectName, tableName, columnName string, err error) {
	index := strings.Index(arg, "_")
	if index < 0 {
		return "", "", "", "", fmt.Errorf("invalid migration name: %s", arg)
	}

	action = arg[:index]
	validActions := map[string]bool{
		"add": true, "drop": true, "update": true, "create": true,
	}
	if !validActions[action] {
		return "", "", "", "", fmt.Errorf("invalid action: %s (expected: add, drop, update, create)", action)
	}

	lastIndex := strings.LastIndex(arg, "_")
	if lastIndex < 0 || arg[lastIndex+1:] != "table" {
		return "", "", "", "", fmt.Errorf("invalid migration suffix in %s (expected: *_table)", arg)
	}

	switch action {
	case "add":
		toIndex := strings.Index(arg, "_to_")
		if toIndex < 0 {
			return "", "", "", "", fmt.Errorf("invalid add migration name: %s (expected: add_<column>_to_<table>_table)", arg)
		}
		columnName = arg[index+1 : toIndex]
		tableName = arg[toIndex+4 : lastIndex]
		objectName = "column"
	case "drop":
		fromIndex := strings.Index(arg, "_from_")
		if fromIndex < 0 {
			tableName = arg[index+1 : lastIndex]
			objectName = "table"
			break
		}
		tableName = arg[fromIndex+6 : lastIndex]
		switch {
		case strings.HasPrefix(arg[index+1:fromIndex], "index_"):
			columnName = strings.TrimPrefix(arg[index+1:fromIndex], "index_")
			objectName = "index"
		case strings.HasPrefix(arg[index+1:fromIndex], "column_"):
			columnName = strings.TrimPrefix(arg[index+1:fromIndex], "column_")
			objectName = "column"
		default:
			return "", "", "", "", fmt.Errorf("invalid drop migration name: %s (expected drop_column_* or drop_index_*)", arg)
		}
	case "create", "update":
		tableName = arg[index+1 : lastIndex]
		objectName = "table"
	}

	if tableName == "" {
		return "", "", "", "", fmt.Errorf("could not parse table name from: %s", arg)
	}

	return action, objectName, tableName, columnName, nil
}

func migrationStubName(action, objectName string) string {
	switch action {
	case "create":
		return "migration_create"
	case "add":
		return "migration_add"
	case "update":
		return "migration_update"
	case "drop":
		switch objectName {
		case "index":
			return "dropindex"
		case "column":
			return "dropcolumn"
		default:
			return "migration_drop"
		}
	default:
		return "migration_update"
	}
}
