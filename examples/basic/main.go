package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	migrate "github.com/gtkit/migratex"
	"github.com/spf13/cobra"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	root, err := newApplication(os.Getenv("APP_MYSQL_DSN"), openMySQL)
	if err != nil {
		return err
	}
	return root.Execute()
}

type databaseOpener func(string) (*gorm.DB, error)

func openMySQL(dsn string) (*gorm.DB, error) {
	return gorm.Open(mysql.Open(dsn), &gorm.Config{})
}

func newApplication(dsn string, openDatabase databaseOpener) (*cobra.Command, error) {
	if dsn == "" {
		return nil, errors.New("APP_MYSQL_DSN is required")
	}

	db, err := openDatabase(dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	root, err := newRoot(db)
	if err != nil {
		return nil, err
	}
	return root, nil
}

func newRoot(db *gorm.DB) (*cobra.Command, error) {
	commands, err := migrate.NewCommands(
		db,
		migrate.WithProjectName("example.com/shop"),
		migrate.WithMigrationDir("database/migrations"),
		migrate.WithTimeout(5*time.Minute),
	)
	if err != nil {
		return nil, fmt.Errorf("create migration commands: %w", err)
	}

	root := &cobra.Command{
		Use:          "shop",
		SilenceUsage: true,
	}
	root.AddCommand(commands.Migrate, commands.Make)
	return root, nil
}
