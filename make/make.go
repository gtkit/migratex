// Package make 命令行的 make 命令.
package make

import (
	"embed"
	"errors"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"strings"

	"github.com/gtkit/migratex/console"
	"github.com/gtkit/migratex/file"
	"github.com/gtkit/migratex/migration"
	"github.com/gtkit/stringx"
	"github.com/spf13/cobra"
)

// Model 参数解释
//
// 单个词，以 User 模型为例：
//
//	{
//	    "TableName": "users",
//	    "StructName": "User",
//	    "StructNamePlural": "Users",
//	    "VariableName": "user",
//	    "VariableNamePlural": "users",
//	    "PackageName": "user"
//	}
//
// 两个词以上，以 TopicComment 模型为例：
//
//	{
//	    "TableName": "topic_comments",
//	    "StructName": "TopicComment",
//	    "StructNamePlural": "TopicComments",
//	    "VariableName": "topicComment",
//	    "VariableNamePlural": "topicComments",
//	    "PackageName": "topic_comment"
//	}
type Model struct {
	TableName          string
	StructName         string
	StructNamePlural   string
	StructFieldName    string
	VariableName       string
	VariableNamePlural string
	PackageName        string
	ActionName         string
	ProjectName        string
	ColumnName         string
	ModelPackageName   string
	ModelsImportPath   string
	DbtxImportPath     string
}

//go:embed stubs
var stubsFS embed.FS

// NewCommand 构建 make 命令树，base 为生成配置（零值字段回退到内置默认值）.
// 返回的命令树持有自身配置副本，多次调用互不影响.
func NewCommand(base Config) *cobra.Command {
	base = normalizeConfig(base)

	root := &cobra.Command{
		Use:   "make",
		Short: "Generate file and code",
	}
	root.PersistentFlags().String("model-dir", "", "Override model output directory")
	root.PersistentFlags().String("repository-dir", "", "Override repository output directory")
	root.PersistentFlags().String("migration-dir", "", "Override migration output directory")
	root.PersistentFlags().String("ddl-dir", "", "Override DDL output directory")
	root.PersistentFlags().String("cmd-dir", "", "Override cmd output directory")

	root.AddCommand(
		newCMDCommand(base),
		newModelCommand(base),
		newMigrationCommand(base),
		newDDLCommand(base),
	)
	return root
}

// makeModelFromString 格式化用户输入的内容.
func makeModelFromString(project, action, name, column string) Model {
	model := Model{}
	model.StructName = stringx.Singular(stringx.ToCamel(name))
	model.StructNamePlural = stringx.Plural(model.StructName)
	model.TableName = stringx.ToSnake(model.StructNamePlural)
	model.VariableName = stringx.ToLowerCamel(model.StructName)
	model.PackageName = stringx.ToSnake(model.StructName)
	model.VariableNamePlural = stringx.ToLowerCamel(model.StructNamePlural)
	model.ActionName = action
	model.ProjectName = project
	model.ColumnName = column
	model.StructFieldName = stringx.ToCamel(column)

	return model
}

func enrichModel(cfg Config, model Model) Model {
	projectName := effectiveProjectName(cfg)
	model.ProjectName = projectName
	model.ModelPackageName = modelPackageName(cfg.ModelDir)
	model.ModelsImportPath = moduleImportPath(projectName, cfg.ModelDir)
	model.DbtxImportPath = moduleImportPath(projectName, filepath.Join(cfg.RepositoryDir, "dbtx"))
	return model
}

// effectiveProjectName 返回生成用的项目名（module path）：调用方显式设置时原样返回；
// 仍是占位符默认值时尝试从当前工作目录的 go.mod 解析，解析失败则退回占位符（由
// requireModulePath 在落盘前统一拦截）.
func effectiveProjectName(cfg Config) string {
	if cfg.ProjectName != defaultProjectName {
		return cfg.ProjectName
	}
	if resolved, err := resolveModulePath("."); err == nil {
		return resolved
	}
	return defaultProjectName
}

// requireModulePath 在生成含导入路径的 Go 代码前校验已确定真实 module path.
// 仍为占位符时返回包装 migration.ErrInvalidArgument 的错误，调用方据此在落盘前中止.
func requireModulePath(cfg Config) error {
	if effectiveProjectName(cfg) != defaultProjectName {
		return nil
	}
	return fmt.Errorf(
		"%w: cannot determine module path; set it with migrate.WithProjectName or run inside a module with a go.mod",
		migration.ErrInvalidArgument,
	)
}

// resolveModulePath 从 startDir 起向上查找 go.mod，返回其 module 指令声明的 path.
// go.mod 缺失、无 module 指令或读取失败时返回包装 migration.ErrInvalidArgument 的错误.
func resolveModulePath(startDir string) (string, error) {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return "", fmt.Errorf("%w: resolve start dir %q: %v", migration.ErrInvalidArgument, startDir, err)
	}

	for {
		goModPath := filepath.Join(dir, "go.mod")
		data, found, readErr := readGoMod(dir)
		switch {
		case readErr != nil:
			return "", fmt.Errorf("%w: read %s: %v", migration.ErrInvalidArgument, goModPath, readErr)
		case found:
			if modPath := parseModuleDirective(data); modPath != "" {
				return modPath, nil
			}
			return "", fmt.Errorf("%w: %s has no module directive", migration.ErrInvalidArgument, goModPath)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("%w: no go.mod found from %q upward", migration.ErrInvalidArgument, startDir)
		}
		dir = parent
	}
}

func readGoMod(dir string) (data []byte, found bool, retErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false, err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil && retErr == nil {
			retErr = closeErr
		}
	}()

	data, err = root.ReadFile("go.mod")
	switch {
	case err == nil:
		return data, true, nil
	case errors.Is(err, os.ErrNotExist):
		return nil, false, nil
	default:
		return nil, false, err
	}
}

// parseModuleDirective 从 go.mod 内容中取首个 module 指令声明的 path；无有效指令返回空串.
// go.mod 的 module 指令恒为单行 `module <path>`，逐行匹配、去行尾注释与可选引号即可.
func parseModuleDirective(data []byte) string {
	for line := range strings.Lines(string(data)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module")
		if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		rest = strings.TrimSpace(rest)
		if idx := strings.Index(rest, "//"); idx >= 0 {
			rest = strings.TrimSpace(rest[:idx])
		}
		return strings.Trim(rest, "\"`")
	}
	return ""
}

// createFileFromStub 读取 stub 文件并进行变量替换.
// 最后一个选项可选，如若传参，应传 map[string]string 类型作为附加的变量替换.
func createFileFromStub(filePath, stubName string, model Model, mode fileWriteMode, variables ...any) error {
	replaces := make(map[string]string)
	if len(variables) > 0 {
		if m, ok := variables[0].(map[string]string); ok {
			replaces = m
		}
	}

	// 读取 stub 模板文件
	modelData, err := stubsFS.ReadFile("stubs/" + stubName + ".stub")
	if err != nil {
		return fmt.Errorf("read stub %s: %w", stubName, err)
	}

	modelStub := string(modelData)

	// 默认替换变量
	replaces["{{VariableName}}"] = model.VariableName
	replaces["{{VariableNamePlural}}"] = model.VariableNamePlural
	replaces["{{StructName}}"] = model.StructName
	replaces["{{StructNamePlural}}"] = model.StructNamePlural
	replaces["{{PackageName}}"] = model.PackageName
	replaces["{{TableName}}"] = model.TableName
	replaces["{{ActionName}}"] = model.ActionName
	replaces["{{ProjectName}}"] = model.ProjectName
	replaces["{{ColumnName}}"] = model.ColumnName
	replaces["{{StructFieldName}}"] = model.StructFieldName
	replaces["{{ModelPackageName}}"] = model.ModelPackageName
	replaces["{{ModelsImportPath}}"] = model.ModelsImportPath
	replaces["{{DbtxImportPath}}"] = model.DbtxImportPath

	for search, replace := range replaces {
		modelStub = strings.ReplaceAll(modelStub, search, replace)
	}

	return writeGeneratedFile(filePath, []byte(modelStub), mode)
}

type fileWriteMode int

const (
	writeFailIfExists fileWriteMode = iota
	writeSkipIfExists
	writeOverwrite
)

func writeGeneratedFile(filePath string, data []byte, mode fileWriteMode) error {
	if file.Exists(filePath) {
		switch mode {
		case writeSkipIfExists:
			return nil
		case writeFailIfExists:
			return fmt.Errorf("%s already exists", filePath)
		case writeOverwrite:
			// continue
		default:
			return errors.New("unsupported file write mode")
		}
	}

	// 生成的 Go 代码统一经 gofmt 规范化：stub 模板无法为变长标识符预对齐
	// struct 字段/tag 列，交由 format.Source 出稿即合规。非 .go 产物（如 .sql）不处理。
	if filepath.Ext(filePath) == ".go" {
		formatted, err := format.Source(data)
		if err != nil {
			return fmt.Errorf("format generated Go file %s: %w", filePath, err)
		}
		data = formatted
	}

	if err := file.CreateDirIfNotExists(filepath.Dir(filePath)); err != nil {
		return fmt.Errorf("create directory for %s: %w", filePath, err)
	}
	if err := file.Put(data, filePath); err != nil {
		return fmt.Errorf("write %s: %w", filePath, err)
	}
	console.Success(fmt.Sprintf("[%s] created.", filePath))
	return nil
}
