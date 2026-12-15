package dao

import "strings"

// likeEscaper 转义 LIKE 通配符与转义符本身，配合 SQL 中的 ESCAPE '!' 使用，
// 避免依赖反斜杠转义，兼容 NO_BACKSLASH_ESCAPES 模式。
var likeEscaper = strings.NewReplacer(
	`!`, `!!`,
	`%`, `!%`,
	`_`, `!_`,
)

func escapeLike(s string) string {
	return likeEscaper.Replace(s)
}

func likePattern(s string) string {
	return "%" + escapeLike(s) + "%"
}
