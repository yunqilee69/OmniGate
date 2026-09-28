package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	mysqldriver "gorm.io/driver/mysql"
	pgdriver "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestNormalizeDriver(t *testing.T) {
	tests := []struct {
		in   string
		want string
		err  bool
	}{
		{"", DriverSQLite, false},
		{"  ", DriverSQLite, false},
		{"sqlite", DriverSQLite, false},
		{"SQLite3", DriverSQLite, false},
		{"mysql", DriverMySQL, false},
		{"MariaDB", DriverMySQL, false},
		{"postgres", DriverPostgres, false},
		{"PostgreSQL", DriverPostgres, false},
		{"pg", DriverPostgres, false},
		{"oracle", "", true},
		{"sqlserver", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := NormalizeDriver(tt.in)
			if tt.err {
				if err == nil {
					t.Fatalf("NormalizeDriver(%q) = %q, want error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeDriver(%q) error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("NormalizeDriver(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestConcat(t *testing.T) {
	d := Dialect{name: DriverMySQL}
	if got := d.Concat("provider", "'/'", "model"); got != "CONCAT(provider, '/', model)" {
		t.Fatalf("mysql concat = %q", got)
	}
	d = Dialect{name: DriverSQLite}
	if got := d.Concat("provider", "'/'", "model"); got != "provider || '/' || model" {
		t.Fatalf("sqlite concat = %q", got)
	}
	d = Dialect{name: DriverPostgres}
	if got := d.Concat("a", "b"); got != "a || b" {
		t.Fatalf("postgres concat = %q", got)
	}
}

func TestBucketSQL(t *testing.T) {
	// 三个后端共用一个片段：单个占位符 + 取模，避免 MySQL 小数除法。
	got := BucketSQL("created_at")
	if got != "created_at - (created_at % ?)" {
		t.Fatalf("BucketSQL = %q", got)
	}
}

func TestConflictFragments(t *testing.T) {
	key := []string{"day", "route"}
	tests := []struct {
		name          string
		wantUpdate    string
		wantIgnoreHas string
		wantIgnoreNot string
	}{
		{DriverSQLite, "ON CONFLICT(day, route) DO UPDATE SET ", "DO NOTHING", "ON DUPLICATE"},
		{DriverPostgres, "ON CONFLICT(day, route) DO UPDATE SET ", "DO NOTHING", "ON DUPLICATE"},
		{DriverMySQL, "ON DUPLICATE KEY UPDATE ", "ON DUPLICATE KEY UPDATE day = day", "DO NOTHING"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Dialect{name: tt.name}
			if got := d.ConflictUpdatePrefix(key); got != tt.wantUpdate {
				t.Fatalf("ConflictUpdatePrefix = %q, want %q", got, tt.wantUpdate)
			}
			ignore := d.ConflictIgnoreTail(key)
			if !strings.Contains(ignore, tt.wantIgnoreHas) {
				t.Fatalf("ConflictIgnoreTail = %q, want contains %q", ignore, tt.wantIgnoreHas)
			}
			if strings.Contains(ignore, tt.wantIgnoreNot) {
				t.Fatalf("ConflictIgnoreTail = %q, must not contain %q", ignore, tt.wantIgnoreNot)
			}
		})
	}
}

// openDryRun 用指定方言开一个离线 GORM 句柄：不连服务器（SkipInitializeWithVersion +
// DisableAutomaticPing），所有 Exec 只渲染 SQL 不执行。这让 mysql / postgres 的语句
// 生成也能在本地测试里核对占位符与参数个数——列名与取值错位只有真实后端才会报错。
func openDryRun(t *testing.T, driver string) *gorm.DB {
	t.Helper()
	var dialector gorm.Dialector
	switch driver {
	case DriverMySQL:
		dialector = mysqldriver.New(mysqldriver.Config{
			DSN: "root:pw@tcp(127.0.0.1:3306)/gw", SkipInitializeWithVersion: true,
		})
	case DriverPostgres:
		dialector = pgdriver.New(pgdriver.Config{
			DSN: "postgres://u:p@127.0.0.1:5432/gw?sslmode=disable", WithoutQuotingCheck: true,
		})
	default:
		t.Fatalf("unsupported dry-run driver %q", driver)
	}
	db, err := gorm.Open(dialector, &gorm.Config{
		Logger:                 logger.Default.LogMode(logger.Silent),
		DryRun:                 true,
		DisableAutomaticPing:   true,
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("open %s dry-run: %v", driver, err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	return db
}

func countPlaceholders(sql string) int {
	return strings.Count(sql, "?") + strings.Count(sql, "$")
}

// countPgPlaceholders 只数 Postgres 渲染出的 $n 占位符：扫描到 "$" 后连续读数字。
// 不能按 token 切——$n 紧跟逗号/括号，且列表切片会把同一个占位符数两遍。
func countPgPlaceholders(sql string) int {
	max := 0
	for i := 0; i < len(sql); i++ {
		if sql[i] != '$' {
			continue
		}
		n := 0
		j := i + 1
		for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
			n = n*10 + int(sql[j]-'0')
			j++
		}
		if j > i+1 && n > max {
			max = n
		}
	}
	return max
}

// renderExec 在 dry-run 句柄上渲染一条 Exec，返回展开后的 SQL。DryRun 下必须从
// 返回的会话句柄取 SQL——db 本身的 Statement 不会被 Exec 更新。
func renderExec(db *gorm.DB, sql string, args ...any) string {
	tx := db.Exec(sql, args...)
	return tx.Statement.SQL.String()
}

func TestUpsertDailySQLPlaceholderAlignment(t *testing.T) {
	log := &RequestLog{
		RequestID: "r1", Route: "glm", Model: "glm-4.6", Provider: "zhipu",
		Status: "success", PromptTokens: 10, CompletionTokens: 20,
		TTFTMs: 100, TotalMs: 500, Tps: 30,
	}
	day := DayKey(time.Now().Unix())
	args := dailyUpsertArgs(log, day, 12345)

	for _, driver := range []string{DriverMySQL, DriverPostgres} {
		t.Run(driver, func(t *testing.T) {
			db := openDryRun(t, driver)
			d := dialectOf(db)
			rendered := renderExec(db, dailyInsertSQL(d, false), args...)
			ph := countPlaceholders(rendered)
			if driver == DriverPostgres {
				ph = countPgPlaceholders(rendered)
			}
			if ph != len(args) {
				t.Fatalf("%s upsert placeholders=%d, args=%d\nsql=%s", driver, ph, len(args), rendered)
			}
			// 方言引导串：MySQL 没有 ON CONFLICT；pg/sqlite 有。
			if driver == DriverMySQL && strings.Contains(rendered, "ON CONFLICT") {
				t.Fatalf("mysql upsert must not use ON CONFLICT: %s", rendered)
			}
			if driver == DriverPostgres && !strings.Contains(rendered, "ON CONFLICT(day, route, model, provider, status) DO UPDATE SET") {
				t.Fatalf("postgres upsert missing conflict clause: %s", rendered)
			}
		})
	}
}

func TestBackfillIgnoreSQLPlaceholderAlignment(t *testing.T) {
	for _, driver := range []string{DriverMySQL, DriverPostgres} {
		t.Run(driver, func(t *testing.T) {
			db := openDryRun(t, driver)
			d := dialectOf(db)
			// Backfill 的参数：5 键列 + 10 汇总列 + 30 桶 + updated_at（与 Backfill 的 args 组装一致）。
			args := []any{20260928, "r", "m", "p", "success",
				int64(1), int64(1), int64(0), int64(10), int64(20), int64(0), 0.0, 100, 0.5, int64(0)}
			args = append(args, make([]any, 30)...)
			args = append(args, int64(12345))
			rendered := renderExec(db, dailyInsertSQL(d, true), args...)
			ph := countPlaceholders(rendered)
			if driver == DriverPostgres {
				ph = countPgPlaceholders(rendered)
			}
			if ph != len(args) {
				t.Fatalf("%s ignore placeholders=%d, args=%d\nsql=%s", driver, ph, len(args), rendered)
			}
		})
	}
}

func TestContentLogSQLPlaceholderAlignment(t *testing.T) {
	cl := &ContentLog{RequestID: "r1", Route: "glm", CreatedAt: 123}
	args := contentLogUpsertArgs(cl)
	if want := 2*len(contentLogCols) - 1; len(args) != want {
		t.Fatalf("contentLogUpsertArgs len=%d, want %d", len(args), want)
	}
	for _, driver := range []string{DriverMySQL, DriverPostgres} {
		t.Run(driver, func(t *testing.T) {
			db := openDryRun(t, driver)
			rendered := renderExec(db, contentLogInsertSQL(dialectOf(db)), args...)
			ph := countPlaceholders(rendered)
			if driver == DriverPostgres {
				ph = countPgPlaceholders(rendered)
			}
			if ph != len(args) {
				t.Fatalf("%s content_log placeholders=%d, args=%d\nsql=%s", driver, ph, len(args), rendered)
			}
		})
	}
}

func TestContentLogDDL(t *testing.T) {
	mysql := (Dialect{name: DriverMySQL}).contentLogDDL()
	if len(mysql) != 1 {
		t.Fatalf("mysql contentLogDDL should be a single statement, got %d", len(mysql))
	}
	if !strings.Contains(mysql[0], "KEY idx_cl_time") {
		t.Fatal("mysql DDL must define the created_at index inline (no CREATE INDEX IF NOT EXISTS)")
	}
	// MySQL 的 TEXT/LONGTEXT 列不允许 DEFAULT：建表会直接报错。
	for _, banned := range []string{"text NOT NULL DEFAULT", "longtext NOT NULL DEFAULT"} {
		if strings.Contains(strings.ToLower(mysql[0]), banned) {
			t.Fatalf("mysql DDL contains %q (TEXT cannot carry DEFAULT)", banned)
		}
	}
	pg := (Dialect{name: DriverPostgres}).contentLogDDL()
	if len(pg) != 2 || !strings.Contains(pg[1], "CREATE INDEX IF NOT EXISTS idx_cl_time") {
		t.Fatalf("postgres DDL should be table + index, got %v", pg)
	}
}

func TestBackfillDayNormalize(t *testing.T) {
	// 三个方言的 normalize 都要折回与 DayKey 一致的 yyyymmdd。
	// 各方言查询返回的原始值不同：SQLite 直接是 yyyymmdd，MySQL/PG 是本地日序号。
	unix := time.Date(2026, 9, 28, 23, 30, 0, 0, time.Local).Unix()
	want := DayKey(unix)
	for _, name := range []string{DriverSQLite, DriverMySQL, DriverPostgres} {
		t.Run(name, func(t *testing.T) {
			d := Dialect{name: name}
			bd := d.backfillDay("created_at")
			raw := int64(0)
			if d.IsSQLite() {
				raw = want // strftime 直出 yyyymmdd
			} else {
				// 模拟后端算出的「本地日序号」：与表达式 (col + offset) / 86400 同口径。
				_, offset := time.Now().Zone()
				raw = (unix + int64(offset)) / 86400
			}
			if got := bd.normalize(raw); got != want {
				t.Fatalf("normalize(%d) = %d, want %d", raw, got, want)
			}
		})
	}
}

func TestAnchorSQLite(t *testing.T) {
	got := Anchor(DriverSQLite, "data/omnigate.db", "")
	if !filepath.IsAbs(got) {
		t.Fatalf("sqlite anchor should be absolute, got %q", got)
	}
	if got != Anchor("", "data/omnigate.db", "") {
		t.Fatal("empty driver should fall back to sqlite")
	}
	if strings.Contains(got, "://") {
		t.Fatalf("sqlite anchor must be a plain path, got %q", got)
	}
}

func TestAnchorMySQLNoCredentials(t *testing.T) {
	dsn := "omni:secret-pw@tcp(10.0.0.9:3306)/gateway?charset=utf8mb4&parseTime=true"
	got := Anchor(DriverMySQL, "", dsn)
	if got != "mysql://10.0.0.9:3306/gateway" {
		t.Fatalf("mysql anchor = %q", got)
	}
	if strings.Contains(got, "secret-pw") || strings.Contains(got, "omni:") {
		t.Fatalf("anchor must not carry credentials: %q", got)
	}
}

func TestAnchorPostgresURLAndKeyword(t *testing.T) {
	url := Anchor(DriverPostgres, "", "postgres://svc:hunter2@db.internal:5432/omnigate?sslmode=require")
	if url != "postgres://db.internal:5432/omnigate" {
		t.Fatalf("postgres url anchor = %q", url)
	}
	if strings.Contains(url, "hunter2") {
		t.Fatalf("anchor must not carry credentials: %q", url)
	}
	kv := Anchor(DriverPostgres, "", "host=db.internal port=5433 dbname=omnigate password=hunter2")
	if kv != "postgres://db.internal:5433/omnigate" {
		t.Fatalf("postgres keyword anchor = %q", kv)
	}
}

func TestAnchorUnparseableDSNFallsBackToHash(t *testing.T) {
	// 解析不出 host/db 的 DSN 退回 sha256 前缀，且同一 DSN 得到同一标识。
	got := Anchor(DriverMySQL, "", "not-a-parseable-dsn")
	if !strings.HasPrefix(got, "mysql://sha256-") {
		t.Fatalf("fallback anchor = %q", got)
	}
	if got != Anchor(DriverMySQL, "", "not-a-parseable-dsn") {
		t.Fatal("fallback anchor must be stable for the same DSN")
	}
}

func TestAnchorRemoteIgnoresPath(t *testing.T) {
	// 远程库的锚不掺 path：同一 DSN 不因 --db 带了别的路径而变。
	a := Anchor(DriverMySQL, "", "root:pw@tcp(10.0.0.9:3306)/gateway")
	b := Anchor(DriverMySQL, "/tmp/whatever.db", "root:pw@tcp(10.0.0.9:3306)/gateway")
	if a != b {
		t.Fatalf("remote anchor should ignore path: %q vs %q", a, b)
	}
}

func TestStoreConfigFields(t *testing.T) {
	// 字段占用检查（无逻辑，防误删字段后无感知）。
	cfg := Config{Driver: DriverSQLite, Path: filepath.Join(t.TempDir(), "x.db")}
	if cfg.Driver != DriverSQLite || cfg.Path == "" {
		t.Fatal("unexpected")
	}
}
