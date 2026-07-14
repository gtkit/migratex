package migration

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

// DBType 数据库类型.
type DBType string

const (
	DBTypeMySQL    DBType = "mysql"
	DBTypePostgres DBType = "postgres"
	DBTypeSQLite   DBType = "sqlite"
)

// DetectDBType 从 GORM Dialector 自动检测数据库类型.
func DetectDBType(db *gorm.DB) DBType {
	name := db.Name()
	switch name {
	case "mysql":
		return DBTypeMySQL
	case "postgres":
		return DBTypePostgres
	case "sqlite":
		return DBTypeSQLite
	default:
		return DBType(name)
	}
}

// CurrentDatabase 获取当前数据库名称.
func CurrentDatabase(db *gorm.DB) string {
	return db.Migrator().CurrentDatabase()
}

// DeleteAllTables 删除所有用户基表（不含 view），列表查询与 DROP 均受 ctx 控制.
func DeleteAllTables(ctx context.Context, db *gorm.DB) error {
	dbType := DetectDBType(db)
	switch dbType {
	case DBTypeMySQL:
		return deleteMySQLTables(ctx, db)
	case DBTypePostgres:
		return deletePostgresTables(ctx, db)
	case DBTypeSQLite:
		return deleteSQLiteTables(ctx, db)
	default:
		return fmt.Errorf("unsupported database type: %s", dbType)
	}
}

func deleteMySQLTables(ctx context.Context, db *gorm.DB) error {
	dbname := CurrentDatabase(db)

	// foreign_key_checks 是连接级设置，必须与 DROP TABLE 在同一连接上执行.
	// 注意不能用事务代替：MySQL 的 DDL 会隐式提交，事务提供不了原子性.
	return db.WithContext(ctx).Connection(func(tx *gorm.DB) (err error) {
		var tables []string
		// 仅枚举基表：information_schema.tables 也包含 view，对 view 发 DROP TABLE 会失败.
		listErr := tx.Table("information_schema.tables").
			Where("table_schema = ? AND table_type = 'BASE TABLE'", dbname).
			Pluck("table_name", &tables).
			Error
		if listErr != nil {
			return fmt.Errorf("list mysql tables: %w", listErr)
		}

		if len(tables) == 0 {
			return nil
		}

		if fkErr := tx.Exec("SET foreign_key_checks = 0").Error; fkErr != nil {
			return fmt.Errorf("disable foreign key checks: %w", fkErr)
		}
		// 连接会被归还连接池，无论删表成败都必须恢复外键检查.
		defer func() {
			if fkErr := tx.Exec("SET foreign_key_checks = 1").Error; fkErr != nil && err == nil {
				err = fmt.Errorf("enable foreign key checks: %w", fkErr)
			}
		}()

		// 不能用 tx.Migrator().DropTable：mysql 驱动的 DropTable 内部会再开一次
		// db.Connection，嵌套在当前单连接回调里会返回 ErrInvalidDB；
		// 直接在同一连接上执行原生 DROP（表名来自 information_schema，反引号包裹）.
		for _, table := range tables {
			if dropErr := tx.Exec("DROP TABLE IF EXISTS `" + table + "`").Error; dropErr != nil {
				return fmt.Errorf("drop table %s: %w", table, dropErr)
			}
		}

		return nil
	})
}

func deletePostgresTables(ctx context.Context, db *gorm.DB) error {
	db = db.WithContext(ctx)
	var tables []string
	err := db.Raw(`
		SELECT tablename FROM pg_tables
		WHERE schemaname = 'public'
	`).Scan(&tables).Error
	if err != nil {
		return fmt.Errorf("list postgres tables: %w", err)
	}

	if len(tables) == 0 {
		return nil
	}

	// CASCADE 删除所有表及其依赖
	for _, table := range tables {
		if err := db.Exec("DROP TABLE IF EXISTS \"" + table + "\" CASCADE").Error; err != nil {
			return fmt.Errorf("drop table %s: %w", table, err)
		}
	}

	return nil
}

func deleteSQLiteTables(ctx context.Context, db *gorm.DB) error {
	db = db.WithContext(ctx)
	var tables []string
	err := db.Raw("SELECT name FROM sqlite_master WHERE type='table' AND name != 'sqlite_sequence'").
		Scan(&tables).Error
	if err != nil {
		return fmt.Errorf("list sqlite tables: %w", err)
	}

	for _, table := range tables {
		if err := db.Migrator().DropTable(table); err != nil {
			return fmt.Errorf("drop table %s: %w", table, err)
		}
	}

	return nil
}
