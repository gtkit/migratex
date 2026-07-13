package make

import (
	"strings"
	"testing"
)

func TestParseMigrationName(t *testing.T) {
	tests := []struct {
		name       string
		arg        string
		action     string
		objectName string
		tableName  string
		columnName string
		wantErr    string
	}{
		{name: "create", arg: "create_users_table", action: "create", objectName: "table", tableName: "users"},
		{name: "update", arg: "update_order_items_table", action: "update", objectName: "table", tableName: "order_items"},
		{name: "add column", arg: "add_email_to_users_table", action: "add", objectName: "column", tableName: "users", columnName: "email"},
		{name: "drop table", arg: "drop_users_table", action: "drop", objectName: "table", tableName: "users"},
		{name: "drop column", arg: "drop_column_email_from_users_table", action: "drop", objectName: "column", tableName: "users", columnName: "email"},
		{name: "drop index", arg: "drop_index_email_from_users_table", action: "drop", objectName: "index", tableName: "users", columnName: "email"},
		{name: "no underscore", arg: "createuserstable", wantErr: "invalid migration name"},
		{name: "unknown action", arg: "rename_users_table", wantErr: "invalid action"},
		{name: "missing table suffix", arg: "create_users", wantErr: "invalid migration suffix"},
		{name: "add without to", arg: "add_email_users_table", wantErr: "invalid add migration name"},
		{name: "drop without column or index", arg: "drop_email_from_users_table", wantErr: "invalid drop migration name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action, objectName, tableName, columnName, err := parseMigrationName(tt.arg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse %s: %v", tt.arg, err)
			}
			if action != tt.action || objectName != tt.objectName || tableName != tt.tableName || columnName != tt.columnName {
				t.Fatalf("parse %s = (%s, %s, %s, %s), want (%s, %s, %s, %s)",
					tt.arg, action, objectName, tableName, columnName,
					tt.action, tt.objectName, tt.tableName, tt.columnName)
			}
		})
	}
}

func TestMigrationStubName(t *testing.T) {
	tests := []struct {
		action     string
		objectName string
		want       string
	}{
		{"create", "table", "migration_create"},
		{"add", "column", "migration_add"},
		{"update", "table", "migration_update"},
		{"drop", "table", "migration_drop"},
		{"drop", "column", "dropcolumn"},
		{"drop", "index", "dropindex"},
	}
	for _, tt := range tests {
		if got := migrationStubName(tt.action, tt.objectName); got != tt.want {
			t.Fatalf("migrationStubName(%s, %s) = %s, want %s", tt.action, tt.objectName, got, tt.want)
		}
	}
}

func TestBuildSQLRejectsInvalidIdentifiers(t *testing.T) {
	opts := addColumnOptions{columnType: "VARCHAR(64)"}

	if _, err := opts.buildSQL("users; DROP TABLE x", "email"); err == nil {
		t.Fatal("invalid table identifier must be rejected")
	}
	if _, err := opts.buildSQL("users", "email'"); err == nil {
		t.Fatal("invalid column identifier must be rejected")
	}

	opts.after = "bad column"
	if _, err := opts.buildSQL("users", "email"); err == nil {
		t.Fatal("invalid --after identifier must be rejected")
	}
}
