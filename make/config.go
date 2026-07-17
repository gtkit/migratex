package make

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"gorm.io/gorm"
)

// defaultProjectName 是 ProjectName 的占位符默认值：调用方未显式设置项目名（module
// path）时保留此值，生成器据此判断需从 go.mod 解析或拒绝落盘含导入路径的 Go 代码。
const defaultProjectName = "project_name"

// Config 控制 make 系列命令的生成目录和 DDL 上下文。
type Config struct {
	ProjectName   string
	ModelDir      string
	RepositoryDir string
	MigrationDir  string
	DDLDir        string
	CmdDir        string
	DB            *gorm.DB
	DDLModels     []any
}

func defaultConfig() Config {
	return Config{
		ProjectName:   defaultProjectName,
		ModelDir:      "internal/models",
		RepositoryDir: "internal/repository",
		MigrationDir:  "database/migrations",
		DDLDir:        "database/ddl",
		CmdDir:        "cmd",
	}
}

func normalizeConfig(cfg Config) Config {
	def := defaultConfig()

	if cfg.ProjectName == "" {
		cfg.ProjectName = defaultProjectName
	}
	cfg.ModelDir = cleanDir(cfg.ModelDir, def.ModelDir)
	cfg.RepositoryDir = cleanDir(cfg.RepositoryDir, def.RepositoryDir)
	cfg.MigrationDir = cleanDir(cfg.MigrationDir, def.MigrationDir)
	cfg.DDLDir = cleanDir(cfg.DDLDir, def.DDLDir)
	cfg.CmdDir = cleanDir(cfg.CmdDir, def.CmdDir)
	cfg.DDLModels = slices.Clone(cfg.DDLModels)

	return cfg
}

func cleanDir(dir, def string) string {
	if strings.TrimSpace(dir) == "" {
		dir = def
	}
	return filepath.Clean(dir)
}

// resolveConfig 在实例基础配置上叠加命令行目录覆盖.
func resolveConfig(cmd *cobra.Command, base Config) Config {
	cfg := base

	if dir := readStringFlag(cmd, "model-dir"); dir != "" {
		cfg.ModelDir = filepath.Clean(dir)
	}
	if dir := readStringFlag(cmd, "repository-dir"); dir != "" {
		cfg.RepositoryDir = filepath.Clean(dir)
	}
	if dir := readStringFlag(cmd, "migration-dir"); dir != "" {
		cfg.MigrationDir = filepath.Clean(dir)
	}
	if dir := readStringFlag(cmd, "ddl-dir"); dir != "" {
		cfg.DDLDir = filepath.Clean(dir)
	}
	if dir := readStringFlag(cmd, "cmd-dir"); dir != "" {
		cfg.CmdDir = filepath.Clean(dir)
	}

	return normalizeConfig(cfg)
}

func readStringFlag(cmd *cobra.Command, name string) string {
	if cmd == nil {
		return ""
	}

	if flag := cmd.Flag(name); flag != nil {
		if value := strings.TrimSpace(flag.Value.String()); value != "" {
			return value
		}
	}

	inherited := cmd.InheritedFlags()
	if inherited == nil {
		return ""
	}
	if flag := inherited.Lookup(name); flag != nil {
		return strings.TrimSpace(flag.Value.String())
	}

	return ""
}

func moduleImportPath(projectName, dir string) string {
	cleaned := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(dir)), "./")
	return path.Join(projectName, cleaned)
}

func modelPackageName(dir string) string {
	return path.Base(filepath.ToSlash(filepath.Clean(dir)))
}

func modelFilePath(cfg Config, model Model) string {
	return filepath.Join(cfg.ModelDir, model.PackageName+".go")
}

func modelBaseFilePath(cfg Config) string {
	return filepath.Join(cfg.ModelDir, "model.go")
}

func modelDocFilePath(cfg Config) string {
	return filepath.Join(cfg.ModelDir, "doc.go")
}

func repositoryDirPath(cfg Config, model Model) string {
	return filepath.Join(cfg.RepositoryDir, model.PackageName)
}

func repositoryFilePath(cfg Config, model Model) string {
	return filepath.Join(repositoryDirPath(cfg, model), model.PackageName+"_i.go")
}

func repositoryUtilFilePath(cfg Config, model Model) string {
	return filepath.Join(repositoryDirPath(cfg, model), model.PackageName+"_util.go")
}

func dbtxFilePath(cfg Config) string {
	return filepath.Join(cfg.RepositoryDir, "dbtx", "dbtx.go")
}

func cmdFilePath(cfg Config, model Model) string {
	return filepath.Join(cfg.CmdDir, model.PackageName+".go")
}

func migrationFilePath(cfg Config, fileName string) string {
	return filepath.Join(cfg.MigrationDir, fileName+".sql")
}

func ddlFilePath(cfg Config, tableName string) string {
	return filepath.Join(cfg.DDLDir, fmt.Sprintf("create_%s_table.sql", tableName))
}
