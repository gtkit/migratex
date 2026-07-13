package migrate_test

import (
	"log"

	migrate "github.com/gtkit/migratex"
	"github.com/gtkit/migratex/migration"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// ExampleNewCommands 展示如何构建命令树并挂载到应用的根命令.
// 迁移执行引擎当前仅支持 MySQL；DSN 需带 parseTime=true.
// 本示例不连接真实数据库，仅演示用法（无 Output 断言，编译校验）.
func ExampleNewCommands() {
	db, err := gorm.Open(mysql.Open("user:pass@tcp(127.0.0.1:3306)/app?parseTime=true"), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	cmds, err := migrate.NewCommands(db,
		migrate.WithProjectName("example.com/app"),
		migrate.WithMigrationDir("database/migrations"),
		migrate.WithLogger(&migration.NopLogger{}),
	)
	if err != nil {
		log.Fatal(err)
	}

	// 挂载到应用根命令：
	// rootCmd.AddCommand(cmds.Migrate, cmds.Make)
	_ = cmds
}
