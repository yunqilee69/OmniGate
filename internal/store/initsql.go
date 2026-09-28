package store

import (
	"fmt"
	"gorm.io/gorm"
	"log/slog"
	"os"
	"strings"
)

// SplitStatements 把一段 SQL 脚本切成可逐条执行的语句。
//
// 不能简单按 ";" 切：分号会出现在字符串字面量、标识符引号、行/块注释里，Postgres 的
// $$ ... $$ 函数体更是整段都算「字符串」。这里按这些边界扫一遍，切点只取引号与注释之外的 ";"，
// 并丢掉只剩空白与注释的片段——MySQL 对「只有注释」的语句会报 ER_EMPTY_QUERY。
//
// 反斜杠转义只在 MySQL 系列开启：默认 sql_mode 下 '\” 是转义引号，而 Postgres 在
// standard_conforming_strings=on（默认）下 '\' 就是普通反斜杠，把它当转义会吞掉后一个引号、
// 把两条语句并成一条。
func (d Dialect) SplitStatements(script string) []string {
	var (
		n     = len(script)
		stmts []string
		start int
		code  bool // 自上个切点以来是否出现过真正的代码（注释与空白不算）
	)
	backslash := d.IsMySQL()
	dollar := !d.IsMySQL() && !d.IsSQLite()

	flush := func(end int) {
		if code {
			if s := strings.TrimSpace(script[start:end]); s != "" {
				stmts = append(stmts, s)
			}
		}
		start, code = end+1, false
	}

	for i := 0; i < n; {
		c := script[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == ';':
			flush(i)
			i++
		case c == '\'':
			code = true
			i = skipQuoted(script, i, '\'', backslash)
		case c == '"':
			code = true
			i = skipQuoted(script, i, '"', false)
		case c == '`':
			code = true
			i = skipQuoted(script, i, '`', false)
		case c == '-' && i+1 < n && script[i+1] == '-':
			i = skipLineComment(script, i)
		case c == '#' && d.IsMySQL():
			i = skipLineComment(script, i)
		case c == '/' && i+1 < n && script[i+1] == '*':
			i = skipBlockComment(script, i)
		case c == '$' && dollar:
			if end, ok := skipDollarQuoted(script, i); ok {
				code = true
				i = end
			} else {
				code = true
				i++
			}
		default:
			code = true
			i++
		}
	}
	flush(n)
	return stmts
}

// skipQuoted 从起始引号 i 扫到闭合引号之后；未闭合时返回字符串末尾。
func skipQuoted(s string, i int, quote byte, backslash bool) int {
	i++ // 跳过起始引号
	for i < len(s) {
		switch {
		case backslash && s[i] == '\\' && i+1 < len(s):
			i += 2
		case s[i] == quote:
			if i+1 < len(s) && s[i+1] == quote { // 引号双写等于一个转义引号
				i += 2
				continue
			}
			return i + 1
		default:
			i++
		}
	}
	return i
}

func skipLineComment(s string, i int) int {
	for i < len(s) && s[i] != '\n' {
		i++
	}
	return i
}

func skipBlockComment(s string, i int) int {
	if end := strings.Index(s[i:], "*/"); end >= 0 {
		return i + end + 2
	}
	return len(s)
}

// skipDollarQuoted 识别 Postgres 的 $tag$ ... $tag$ 字面量（tag 可为空，即 $$ ... $$），
// 返回结束位置。未闭合时整段吞掉，避免把函数体里的分号当成语句边界。
func skipDollarQuoted(s string, i int) (int, bool) {
	end := i + 1
	for end < len(s) && (s[end] == '_' || isASCIIAlnum(s[end])) {
		end++
	}
	if end >= len(s) || s[end] != '$' {
		return 0, false
	}
	tag := s[i : end+1]
	rest := strings.Index(s[end+1:], tag)
	if rest < 0 {
		return len(s), true
	}
	return end + 1 + rest + len(tag), true
}

func isASCIIAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// runInitSQL 执行启动层配置里的初始化 SQL：先按给出顺序执行脚本文件，最后执行内联片段。
//
// 每条语句单独执行、失败立即中止启动。相反的做法（记个警告继续跑）会让「建表脚本半途而废」
// 变成运行期某个更难定位的错误。语句按方言切分，见 Dialect.SplitStatements。
func runInitSQL(db *gorm.DB, d Dialect, files []string, inline string) error {
	execScript := func(stmts []string, src string) error {
		for i, stmt := range stmts {
			if err := db.Exec(stmt).Error; err != nil {
				return fmt.Errorf("初始化 SQL 第 %d 条执行失败: %w", i+1, err)
			}
		}
		slog.Info("init sql applied", "source", src, "statements", len(stmts))
		return nil
	}

	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("读取初始化 SQL 文件失败: %w", err)
		}
		if err := execScript(d.SplitStatements(string(data)), path); err != nil {
			return fmt.Errorf("初始化 SQL 文件 %s: %w", path, err)
		}
	}
	if stmts := d.SplitStatements(inline); len(stmts) > 0 {
		if err := execScript(stmts, "database.init_sql_inline"); err != nil {
			return err
		}
	}
	return nil
}
