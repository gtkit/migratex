package migration

import "errors"

var (
	// ErrInvalidArgument 表示调用方传入了非法参数（nil db、非法版本号等）。
	ErrInvalidArgument = errors.New("migratex: invalid argument")

	// ErrUnsupportedDatabase 表示当前数据库方言不受支持。
	ErrUnsupportedDatabase = errors.New("migratex: unsupported database")

	// ErrLintFailed 表示 lint 发现了至少一个错误级问题。
	ErrLintFailed = errors.New("migratex: migration lint failed")
)
