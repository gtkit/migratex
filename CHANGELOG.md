# Changelog

本文件记录 migratex 的所有版本变更，格式遵循 [Keep a Changelog 1.1.0](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循 [Semantic Versioning 2.0.0](https://semver.org/lang/zh-CN/)。

## [Unreleased]

### Changed

- **⚠ 命令行为变化**：`migrate down`、`migrate down-to`、`migrate reset` 与 `migrate refresh` 现在必须显式传入 `--force` 才会执行，避免生产环境误触发回滚或重建
- `make tag` 现在只在干净工作区和完整发布门禁通过后创建本地中文附注标签；不再自动递增版本、创建 commit 或推送远端

### Fixed

- 非法迁移 Option（空目录、空项目名、非正超时、nil logger）现在会在构建命令树时明确返回参数错误，不再静默回退默认配置
- `mark-applied` 在连接池上限为 1 时复用持锁连接读取版本表，避免等待自身连接至超时
- 迁移 context 超时或取消后，MySQL advisory lock 的释放使用独立短超时，避免清理路径无限等待
- 发布门禁新增 gofumpt、gosec 与 govulncheck，未格式化代码、安全扫描失败或漏洞数据库不可访问时均阻止发布
- `make model` 生成的 model 文件不再包含无主 TODO 标记

## [0.3.0] - 2026-07-17

### Added

- `make model` 与 `make migration create_<table>_table` 现在会额外生成 `<RepositoryDir>/dbtx/dbtx.go` 事务支撑包（`dbtx.DB` 收口 + `Manager.Do` 事务管理器），生成的仓储默认事务安全；该文件 `writeSkipIfExists`，已存在则不覆盖
- 新增 `WithCmdDir(dir string)` Option 与 `--cmd-dir` flag，用于配置 `make cmd` 的输出目录（默认 `cmd`）
- `make model`、`make cmd`、`make migration create_<table>_table` 在未设置 `WithProjectName` 时，自动从执行目录向上查找项目 `go.mod` 解析 module path 作为生成代码 import 前缀；既未设置又无法解析时，这些生成命令返回包装 `migration.ErrInvalidArgument` 的错误并拒绝落盘（`migrate`/`lint`/`help` 不受影响）

### Changed

- `make model` / `make migration create_<table>_table` 生成的 repository 脚手架方法契约对齐现行规范：`Get` 改为 `(<Model>, found bool, err error)` 三元返回并把 `gorm.ErrRecordNotFound` 拦在仓储内（不再静默吞错）；动态字段 `IsExist(field, value)` 替换为强类型 `ExistsByID(ctx, id int64) (bool, error)`；移除泛化 `GetBy`/`All`；`mdbCtx` 改为经 `dbtx.DB(ctx, r.db)` 事务收口。仅影响新生成文件，既有文件受 `writeSkipIfExists` 保护不被改写
- **⚠ 生成物行为变化**：`make model` 生成的 model / repository 去业务耦合——移除 `<Struct>ListPaging` 结构与仓储 `Paginate` 方法（分页改由使用方按需实现，README 提供纯 `gorm` 示例），模型序列化由 `github.com/gtkit/json` 改用标准库 `encoding/json`。生成的 model / repository / dbtx 现只依赖标准库与 `gorm`，可在全新空项目直接 `go build`。既有文件受 `writeSkipIfExists` 保护不被改写；依赖旧脚手架 `Paginate`/`ListPaging` 的项目需按 README 示例自行补齐
- `make cmd` 生成的命令脚手架不再假设包级 `rootCmd`、去掉 `init()` 自动注册，改为只导出 `Cmd<Struct>` 命令变量，由使用方在自己的 root 命令上显式 `AddCommand` 注册

### Fixed

- `make model` / `make migration create_*` 生成的所有 `.go` 文件现在统一经 gofmt 规范化后落盘：修复此前 `<Struct>ListPaging` 等 struct 字段/tag 列因模板无法为变长标识符预对齐而产生的非 gofmt 排版

## [0.2.1] - 2026-07-15

### Changed

- `make ddl`、`make ddl diff` 与 `make migration create_<table>_table --from-model` 生成的 `CREATE TABLE` 语句改为多行缩进排版（每个列/约束独占一行），结构清晰、便于审阅；仅调整排版，SQL 语义不变

## [0.2.0] - 2026-07-15

### Added

- `make migration create_<table>_table --from-model` 可从已注册的 GORM 模型生成固定的可执行 SQL 建表迁移，并生成对应的回滚语句
- `migrate down --step=N`：一次最多回滚 N 条已应用迁移（默认 1），已应用不足 N 条时回滚全部并成功
- `migrate refresh`：单锁内先回滚全部再重跑全部（走各迁移 Down/Up，不删表）；会执行所有 Down、可能删除字段/表与数据，非常规生产命令
- `migrate mark-applied [--to <version>] --force`：把 pending 版本标记为已应用而不执行迁移 SQL，用于 baseline 已存在等价 schema 的存量数据库

## [0.1.0] - 2026-07-14

> 首个发布版本；其中“破坏性调整”相对未发布的开发版记录，无已发布下游受影响。

### Added

- 发布门禁新增默认 80% 的全仓库 Go 测试覆盖率校验，并在创建标签前先检查工作区和目标标签状态
- 新增可编译的 GORM + Cobra 接入示例，并补充从迁移开发到生产部署和故障恢复的完整使用文档
- 新增 `migrate.NewCommands(db, opts...)` 实例化命令 API，一次调用返回 `migrate` 与 `make` 两棵独立命令树，多实例互不影响
- 迁移执行引擎接入 `pressly/goose/v3` Provider：读取、排序、执行 up/down、版本管理（`goose_db_version` 表）全部由 goose 完成
- 新增 MySQL `GET_LOCK` 会话锁（实现 goose `lock.SessionLocker`）：写类迁移命令跨进程互斥，锁名由数据库名与版本表名稳定派生，等待时长跟随 `WithTimeout`
- `migrate status` 输出当前版本、每个迁移的 Applied/Pending 与执行时间，并检测**孤儿版本**（版本表有记录但源文件缺失——goose 自身 Status 的盲区）；真正只读——不获取迁移锁、不创建版本表，可与执行中的迁移并行
- `migrate pretend` 打印 pending 迁移文件及其 Up SQL，不执行任何语句；与 status 同样只读（二者直查版本表，不经会加锁建表的 goose `Provider.Status`）
- `migrate fresh --force` 从删表起全程持有迁移锁，删表窗口不与其他迁移交错；仅删除基表，不对 view 发 `DROP TABLE`；需要连接池至少 2 条连接（一条持锁），`SetMaxOpenConns(1)` 时快速返回明确错误而非等待超时
- `migrate down-to <version>` 支持回滚到指定版本；`migrate reset` 回滚全部
- `migrate lint` 重写为纯静态检查（不连数据库，可进 CI）：版本重复/非法命名/非法版本、版本前缀非合法 14 位 UTC 时间戳（`nonstandard_version`，error——版本号强约束为生成器时间戳格式，不兼容任意正整数）、缺 Up/Down、空 Up（未完成迁移）、空 Down（goose 会把空 Down 当成功回滚并删版本记录，造成漂移）、`statement_block_not_supported`、DDL 缺 `NO TRANSACTION` 标注（warning）；`--strict` 下 warning 也失败
- 写类命令（up/down/down-to/reset/fresh）在触碰数据库前强制执行静态 lint，存在 error 级问题（如 `empty_up`/`empty_down` 半成品）时拒绝执行，防止半成品迁移被 goose 静默记为成功
- `make migration` 生成 goose 注解的单文件 SQL 迁移：版本号恒为合法 14 位 UTC 时间戳且严格递增（同秒冲突/时钟回拨取现有最大版本的下一秒）；生成前校验目录中**全部**存量文件的版本合法性，任何非法即拒绝生成；全部校验通过前不写任何文件（`create_*` 校验失败不再留下 model/repository 孤儿脚手架）；`add_*` 必须提供 `--type`，拒绝生成不可执行产物；`update_*`/`drop_*` 生成待补全草稿，未补全前被 lint 与写类命令拦截；MySQL DDL 模板自带 `-- +goose NO TRANSACTION`
- 新增 `migration.Lint(dir)`、`migration.DefaultLogger()` 导出 API
- goose 日志经 `WithLogger` 注入的 `migration.Logger` 统一输出（不引入 log/slog）
- MySQL 集成测试套件（`MIGRATEX_MYSQL_DSN` 环境变量门控，覆盖 up/down/down-to/reset/status/pretend/fresh/乱序报错/孤儿检测/并发互斥/生成器端到端）

### Changed

- **⚠ 破坏性调整**：迁移文件从"编译进二进制的 Go 代码 + init 注册"全面改为 goose 单文件 SQL（`<纯数字版本>_<名称>.sql`）；生成器时间戳格式从 `2006_01_02_150405` 改为 `20060102150405`
- **⚠ 破坏性调整**：迁移执行引擎仅支持 MySQL，其他方言 `NewCommands` 返回 `ErrUnsupportedDatabase`（PostgreSQL/SQLite 后续按需恢复）
- **⚠ 破坏性调整**：migrate 命令面收敛为 `up / down / down-to / reset / status / pretend / fresh --force / lint`；删除 `pending`（并入 status）与 `refresh`（等价 reset + up）；`down` 语义从"回滚最后一个 batch"改为"回滚最新一条已应用迁移"（goose 无 batch 概念）
- **⚠ 破坏性调整**：版本表从自研 `migrations` 表（batch + checksum）改为 goose 默认 `goose_db_version`；不提供旧表数据迁移（无已发布用户）
- **⚠ 破坏性调整**：`migration.DeleteAllTables` 签名改为 `DeleteAllTables(ctx context.Context, db *gorm.DB)`，删表全程受 ctx/超时控制
- 乱序迁移防线：已应用版本之前的"迟到"迁移执行时报错而非静默跳过（goose 默认行为，不暴露 allow-missing 开关）；修复路径为重命名版本号后重新执行
- 迁移失败不再有锁死状态：失败迁移不记入版本表，修复后重跑即重试；MySQL 部分 DDL 已生效的恢复流程见 README

### Removed

- **⚠ 破坏性调整**：删除自研迁移执行引擎的全部导出符号——`migration.Migrator`、`NewMigrator`、`MigratorOption`、`WithRegistry`、`WithLockName`（含 `migrate.WithLockName` Option）、`Registry`、`NewRegistry`、`migration.Add`、`MigrateFunc`、`MigrationFile`、`Migration` 模型、`MigrationStatus`
- **⚠ 破坏性调整**：删除 sentinel 错误 `ErrMigrationDrift`、`ErrIrreversible`、`ErrUnfinished` 及 `Irreversible()`、`Unfinished()` 辅助函数（面向 Go 回调迁移的机制，SQL 迁移下由 lint 的 `empty_up` 与 status 的孤儿检测接替）
- **⚠ 破坏性调整**：删除 `migration.LintOptions`（lint 不再连接数据库，`--skip-db` 随之移除）；`Lint` 从 `Migrator` 方法改为 `migration.Lint(dir string)` 函数
- 删除迁移目录的 `doc.go` 生成逻辑与 Go 迁移 stub（`migration_add_raw`/`migration_add_mysql`/`migration_doc`）

### Fixed

- 限制迁移、预演和 DDL 对比的文件读取范围，并将生成文件权限收紧为仅所有者可读写，避免路径越界与过宽权限
- 修复删除类迁移可"假回滚"的问题：drop/update 骨架的空 Down 会被 goose 静默当作成功回滚并删除版本记录，造成"版本已回滚、schema 未恢复"的漂移；现由 `empty_down` 检查与写类命令执行前强制 lint 拦截
- 修复 `fresh` 在获取迁移锁之前删表、删表窗口可与其他实例迁移交错的问题
- 修复 MySQL 删表会把 view 一并枚举并对其发出 `DROP TABLE` 的问题（枚举限定 `table_type = 'BASE TABLE'`）
- 修复 `NewCommands` 传入 nil Option 时 panic 的问题：nil Option 被忽略
- 修复 MySQL `fresh` 删表时嵌套 `db.Connection` 导致的 `ErrInvalidDB`：gorm mysql 驱动的 `Migrator().DropTable` 内部会再开一次连接回调，改为在同一连接上执行原生 `DROP TABLE`，保证与 `foreign_key_checks` 开关同连接
