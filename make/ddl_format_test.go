package make

import "testing"

func TestFormatCreateTableDDL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "multi column create table",
			in:   "CREATE TABLE `users` (`id` integer PRIMARY KEY AUTOINCREMENT,`email` text NOT NULL,`created_at` datetime NOT NULL);",
			want: "CREATE TABLE `users` (\n" +
				"  `id` integer PRIMARY KEY AUTOINCREMENT,\n" +
				"  `email` text NOT NULL,\n" +
				"  `created_at` datetime NOT NULL\n" +
				");",
		},
		{
			name: "keeps type and key parens intact",
			in:   "CREATE TABLE `t` (`price` DECIMAL(10,2) NOT NULL,`ts` datetime(3) NULL,PRIMARY KEY (`id`),INDEX `idx_a_b` (`a`,`b`)) ENGINE=InnoDB;",
			want: "CREATE TABLE `t` (\n" +
				"  `price` DECIMAL(10,2) NOT NULL,\n" +
				"  `ts` datetime(3) NULL,\n" +
				"  PRIMARY KEY (`id`),\n" +
				"  INDEX `idx_a_b` (`a`,`b`)\n" +
				") ENGINE=InnoDB;",
		},
		{
			name: "ignores commas inside string literals",
			in:   "CREATE TABLE `t` (`a` int NOT NULL,`b` varchar(20) DEFAULT 'x,y' COMMENT 'hello, world');",
			want: "CREATE TABLE `t` (\n" +
				"  `a` int NOT NULL,\n" +
				"  `b` varchar(20) DEFAULT 'x,y' COMMENT 'hello, world'\n" +
				");",
		},
		{
			name: "single column stays inline",
			in:   "CREATE TABLE `t` (`id` integer);",
			want: "CREATE TABLE `t` (`id` integer);",
		},
		{
			name: "non create table untouched",
			in:   "CREATE UNIQUE INDEX `idx_users_email` ON `users`(`email`);",
			want: "CREATE UNIQUE INDEX `idx_users_email` ON `users`(`email`);",
		},
		{
			name: "alter table untouched",
			in:   "ALTER TABLE `users` ADD COLUMN `age` int NOT NULL DEFAULT 0;",
			want: "ALTER TABLE `users` ADD COLUMN `age` int NOT NULL DEFAULT 0;",
		},
		{
			name: "unbalanced parens returned as is",
			in:   "CREATE TABLE `t` (`id` integer;",
			want: "CREATE TABLE `t` (`id` integer;",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatCreateTableDDL(tt.in); got != tt.want {
				t.Fatalf("formatCreateTableDDL()\n got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}
