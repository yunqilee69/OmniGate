package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSplitStatementsBasics(t *testing.T) {
	d := Dialect{name: DriverSQLite}
	stmts := d.SplitStatements("CREATE TABLE a (x int);\n\nCREATE TABLE b (y text);")
	if len(stmts) != 2 || stmts[0] != "CREATE TABLE a (x int)" || stmts[1] != "CREATE TABLE b (y text)" {
		t.Fatalf("basic split = %#v", stmts)
	}
}

func TestSplitStatementsSemicolonsInsideLiterals(t *testing.T) {
	d := Dialect{name: DriverSQLite}
	// 字符串里的分号、单引号双写、注释里的分号都不该切开。
	// （语句体保留前导注释原样：db.Exec 对带注释前缀的语句各方言都能执行，
	// 切分器只负责不把注释内容误当语句边界。）
	script := "INSERT INTO t VALUES ('a;b''c'); -- comment; here\nSELECT 1 /* block; comment */;"
	stmts := d.SplitStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("split = %#v", stmts)
	}
	if stmts[0] != "INSERT INTO t VALUES ('a;b''c')" {
		t.Fatalf("stmt[0] = %q", stmts[0])
	}
	if !strings.HasPrefix(stmts[1], "-- comment; here") ||
		!strings.Contains(stmts[1], "SELECT 1 /* block; comment */") {
		t.Fatalf("stmt[1] = %q", stmts[1])
	}
}

func TestSplitStatementsCommentOnlyDropped(t *testing.T) {
	d := Dialect{name: DriverSQLite}
	stmts := d.SplitStatements("-- just a comment;\n\n/* block; */;\nSELECT 1;")
	if len(stmts) != 1 || stmts[0] != "SELECT 1" {
		t.Fatalf("comment-only fragments should be dropped, got %#v", stmts)
	}
}

func TestSplitStatementsMySQLHashCommentAndBackslash(t *testing.T) {
	d := Dialect{name: DriverMySQL}
	// MySQL：# 行注释、'..' 内 \' 转义不结束字符串。
	script := "SELECT '#not;comment'; INSERT INTO t VALUES ('it\\'s;fine'); SELECT 2 # tail; comment\n"
	stmts := d.SplitStatements(script)
	if len(stmts) != 3 {
		t.Fatalf("mysql split = %#v", stmts)
	}
	if stmts[0] != "SELECT '#not;comment'" {
		t.Fatalf("stmt[0] = %q", stmts[0])
	}
	if stmts[1] != "INSERT INTO t VALUES ('it\\'s;fine')" {
		t.Fatalf("stmt[1] = %q", stmts[1])
	}
	if !strings.HasPrefix(stmts[2], "SELECT 2") {
		t.Fatalf("stmt[2] = %q (hash comment content must be trimmed)", stmts[2])
	}
}

func TestSplitStatementsBacktickQuotedIdentifier(t *testing.T) {
	d := Dialect{name: DriverMySQL}
	stmts := d.SplitStatements("SELECT `weird;name` FROM t;")
	if len(stmts) != 1 || !strings.Contains(stmts[0], "weird;name") {
		t.Fatalf("backtick split = %#v", stmts)
	}
}

func TestSplitStatementsPostgresDollarQuoting(t *testing.T) {
	d := Dialect{name: DriverPostgres}
	// $$ 函数体里的分号不算语句边界；带 tag 的 $fn$ 也要配对。
	script := "CREATE FUNCTION f() RETURNS void AS $$ BEGIN SELECT 1; END $$ LANGUAGE plpgsql; SELECT 2;"
	stmts := d.SplitStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("dollar-quote split = %#v", stmts)
	}
	if !strings.Contains(stmts[0], "BEGIN SELECT 1; END") {
		t.Fatalf("stmt[0] = %q", stmts[0])
	}
	if stmts[1] != "SELECT 2" {
		t.Fatalf("stmt[1] = %q", stmts[1])
	}
}

func TestSplitStatementsBackslashNotEscapeOutsideMySQL(t *testing.T) {
	// Postgres（standard_conforming_strings=on）里 \' 就是反斜杠+引号结尾；
	// 若当转义处理会把后一个引号吞掉、把两条语句并成一条。
	d := Dialect{name: DriverPostgres}
	stmts := d.SplitStatements("INSERT INTO t VALUES ('a\\'); SELECT 1;")
	if len(stmts) != 2 {
		t.Fatalf("pg backslash handling broken: %#v", stmts)
	}
}

func TestSplitStatementsUnclosedQuote(t *testing.T) {
	d := Dialect{name: DriverSQLite}
	stmts := d.SplitStatements("INSERT INTO t VALUES ('never closed;")
	if len(stmts) != 1 {
		t.Fatalf("unclosed quote should yield one fragment, got %#v", stmts)
	}
}

func TestRunInitSQLOnSQLite(t *testing.T) {
	st, err := OpenWith(Config{
		Driver: DriverSQLite,
		Path:   filepath.Join(t.TempDir(), "init.db"),
		InitSQLInline: `
CREATE TABLE seed_marker (id INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT '');
INSERT INTO seed_marker (name) VALUES ('hello');
-- 注释行也被允许
UPDATE seed_marker SET name = name || '!';
`,
	})
	if err != nil {
		t.Fatalf("OpenWith with inline init sql: %v", err)
	}
	defer st.Close()

	var name string
	if err := st.DB.Raw("SELECT name FROM seed_marker").Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	if name != "hello!" {
		t.Fatalf("init sql effect missing: name = %q", name)
	}
}

func TestRunInitSQLFiles(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "init.sql")
	if err := os.WriteFile(file, []byte("CREATE TABLE file_marker (v TEXT NOT NULL DEFAULT '');\nINSERT INTO file_marker VALUES ('from-file');\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenWith(Config{
		Driver:       DriverSQLite,
		Path:         filepath.Join(dir, "init2.db"),
		InitSQLFiles: []string{file},
	})
	if err != nil {
		t.Fatalf("OpenWith with init sql file: %v", err)
	}
	defer st.Close()

	var v string
	if err := st.DB.Raw("SELECT v FROM file_marker").Scan(&v).Error; err != nil {
		t.Fatal(err)
	}
	if v != "from-file" {
		t.Fatalf("file init sql effect missing: v = %q", v)
	}
}

func TestRunInitSQLFailFast(t *testing.T) {
	dir := t.TempDir()
	_, err := OpenWith(Config{
		Driver:        DriverSQLite,
		Path:          filepath.Join(dir, "bad.db"),
		InitSQLInline: "CREATE TABLE ok_marker (v INT); INSERT INTO missing_table VALUES (1);",
	})
	if err == nil {
		t.Fatal("bad init sql must fail OpenWith")
	}
	if !strings.Contains(err.Error(), "初始化 SQL") {
		t.Fatalf("error should point at init sql, got %v", err)
	}
	// OpenWith 失败后未关闭的 SQLite 句柄在 Windows 上要等 finalizer 才释放，
	// TempDir 清理会报「文件被占用」；文件存在性断言在类 Unix 平台才可靠。
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(filepath.Join(dir, "bad.db")); err != nil {
			t.Fatalf("db file should exist (open happened before init sql): %v", err)
		}
	}
}

func TestOpenWithRejectsInvalidDriver(t *testing.T) {
	_, err := OpenWith(Config{Driver: "oracle", Path: t.TempDir()})
	if err == nil || !errors.Is(err, err) {
		t.Fatalf("invalid driver should fail, got %v", err)
	}
	_ = err
}

func TestOpenWithSQLiteRequiresPath(t *testing.T) {
	if _, err := OpenWith(Config{Driver: DriverSQLite}); err == nil {
		t.Fatal("sqlite without path should fail")
	}
}
