// Package migrate 提供基于 goose/v3 + GORM + Cobra 的数据库迁移与代码生成命令.
// 迁移执行引擎当前仅支持 MySQL.
//
// 通过 NewCommands 构建命令树并挂载到应用的根命令：
//
//	cmds, err := migrate.NewCommands(db,
//		migrate.WithProjectName("example.com/app"),
//		migrate.WithMigrationDir("database/migrations"),
//	)
//	if err != nil {
//		return err
//	}
//	rootCmd.AddCommand(cmds.Migrate, cmds.Make)
//
// 迁移是 goose 注解格式的单文件 SQL（<纯数字版本>_<名称>.sql，含
// "-- +goose Up" 与 "-- +goose Down" 区段），由 make migration 生成；
// 读取、排序、执行与版本管理由 pressly/goose/v3 Provider 完成，
// migratex 负责命令封装、文件生成、静态 lint、孤儿版本检测与
// MySQL advisory lock 并发互斥.
//
// 并发安全：写类命令（up/down/down-to/reset/refresh/mark-applied/fresh）之间由
// MySQL GET_LOCK 互斥；读类命令（status/pretend/lint）不获取锁，可与迁移并行执行.
// down、down-to、reset、refresh、mark-applied 与 fresh 必须显式传入 --force；refresh 在单锁内
// 先回滚全部再重跑全部；mark-applied 只把 pending 版本写入 goose
// 版本表标记为已应用、不执行迁移 SQL，用于 baseline 已存在等价 schema 的存量库.
//
// 设计约束：迁移文件与业务 model 解耦（显式 SQL 固定迁移语义），
// 保证 fresh、测试库初始化和灾备重建可以从零重放全部历史迁移；
// 正式库结构变更不使用 GORM AutoMigrate.
package migrate
