# Changelog

本文件记录 migratex 的所有版本变更，格式遵循 [Keep a Changelog 1.1.0](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循 [Semantic Versioning 2.0.0](https://semver.org/lang/zh-CN/)。

## [Unreleased]

> 项目尚未发布任何 tag。本区段描述首个版本（v0.1.0）的完整能力，其中"破坏性调整"相对未发布的开发版记录，无已发布下游受影响。

### Added

- 新增 `migrate.NewCommands(db, opts...)` 实例化命令 API，一次调用返回 `migrate` 与 `make` 两棵独立命令树，多实例互不影响
- 迁移执行引擎接入 `pressly/goose/v3` Provider：读取、排序、执行 up/down、版本管理（`goose_db_version` 表）全部由 goose 完成
- 新增 MySQL `GET_LOCK` 会话锁（实现 goose `lock.SessionLocker`）：写类迁移命令跨进程互斥，锁名由数据库名与版本表名稳定派生，等待时长跟随 `WithTimeout`
- `migrate status` 输出当前版本、每个迁移的 Applied/Pending 与执行时间，并检测**孤儿版本**（版本表有记录但源文件缺失——goose 自身 Status 的盲区）
- `migrate pretend` 打印 pending 迁移文件及其 Up SQL，不执行任何语句
- `migrate down-to <version>` 支持回滚到指定版本；`migrate reset` 回滚全部
- `migrate lint` 重写为纯静态检查（不连数据库，可进 CI）：版本重复/非法命名/非法版本、缺 Up/Down、空 Up（未完成迁移）、`statement_block_not_supported`、DDL 缺 `NO TRANSACTION` 标注（warning）；`--strict` 下 warning 也失败
- `make migration` 生成 goose 注解的单文件 SQL 迁移：14 位 UTC 时间戳版本号且严格递增（同秒冲突自动取最大版本 +1）；`add_*` 必须提供 `--type`，拒绝生成半成品；MySQL DDL 模板自带 `-- +goose NO TRANSACTION`
- 新增 `migration.Lint(dir)`、`migration.DefaultLogger()` 导出 API
- goose 日志经 `WithLogger` 注入的 `migration.Logger` 统一输出（不引入 log/slog）
- MySQL 集成测试套件（`MIGRATEX_MYSQL_DSN` 环境变量门控，覆盖 up/down/down-to/reset/status/pretend/fresh/乱序报错/孤儿检测/并发互斥/生成器端到端）

### Changed

- **⚠ 破坏性调整**：迁移文件从"编译进二进制的 Go 代码 + init 注册"全面改为 goose 单文件 SQL（`<纯数字版本>_<名称>.sql`）；生成器时间戳格式从 `2006_01_02_150405` 改为 `20060102150405`
- **⚠ 破坏性调整**：迁移执行引擎仅支持 MySQL，其他方言 `NewCommands` 返回 `ErrUnsupportedDatabase`（PostgreSQL/SQLite 后续按需恢复）
- **⚠ 破坏性调整**：migrate 命令面收敛为 `up / down / down-to / reset / status / pretend / fresh --force / lint`；删除 `pending`（并入 status）与 `refresh`（等价 reset + up）；`down` 语义从"回滚最后一个 batch"改为"回滚最新一条已应用迁移"（goose 无 batch 概念）
- **⚠ 破坏性调整**：版本表从自研 `migrations` 表（batch + checksum）改为 goose 默认 `goose_db_version`；不提供旧表数据迁移（无已发布用户）
- 乱序迁移防线：已应用版本之前的"迟到"迁移执行时报错而非静默跳过（goose 默认行为，不暴露 allow-missing 开关）；修复路径为重命名版本号后重新执行
- 迁移失败不再有锁死状态：失败迁移不记入版本表，修复后重跑即重试；MySQL 部分 DDL 已生效的恢复流程见 README

### Removed

- **⚠ 破坏性调整**：删除自研迁移执行引擎的全部导出符号——`migration.Migrator`、`NewMigrator`、`MigratorOption`、`WithRegistry`、`WithLockName`（含 `migrate.WithLockName` Option）、`Registry`、`NewRegistry`、`migration.Add`、`MigrateFunc`、`MigrationFile`、`Migration` 模型、`MigrationStatus`
- **⚠ 破坏性调整**：删除 sentinel 错误 `ErrMigrationDrift`、`ErrIrreversible`、`ErrUnfinished` 及 `Irreversible()`、`Unfinished()` 辅助函数（面向 Go 回调迁移的机制，SQL 迁移下由 lint 的 `empty_up` 与 status 的孤儿检测接替）
- **⚠ 破坏性调整**：删除 `migration.LintOptions`（lint 不再连接数据库，`--skip-db` 随之移除）；`Lint` 从 `Migrator` 方法改为 `migration.Lint(dir string)` 函数
- 删除迁移目录的 `doc.go` 生成逻辑与 Go 迁移 stub（`migration_add_raw`/`migration_add_mysql`/`migration_doc`）

### Fixed

- 修复 MySQL `fresh` 删表时嵌套 `db.Connection` 导致的 `ErrInvalidDB`：gorm mysql 驱动的 `Migrator().DropTable` 内部会再开一次连接回调，改为在同一连接上执行原生 `DROP TABLE`，保证与 `foreign_key_checks` 开关同连接
