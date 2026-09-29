package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// 支持的数据库类型（启动层 database.driver）。
const (
	DriverSQLite   = "sqlite"
	DriverMySQL    = "mysql"
	DriverPostgres = "postgres"
)

// NormalizeDriver 归一驱动名。空值按 sqlite 处理（默认后端），并接受常见别名，
// 让 config.yaml 里写 postgresql / pg / mariadb 也能直接用。
func NormalizeDriver(name string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", DriverSQLite, "sqlite3":
		return DriverSQLite, nil
	case DriverMySQL, "mariadb":
		return DriverMySQL, nil
	case DriverPostgres, "postgresql", "pg":
		return DriverPostgres, nil
	}
	return "", fmt.Errorf("不支持的 database.driver %q（支持 sqlite / mysql / postgres）", name)
}

// Dialect 汇总各后端在 SQL 语法上的差异。差异全部收在这里的方法里，
// 业务代码（rollup / cleanup / stats）只取片段，不再各自写方言分支。
type Dialect struct{ name string }

func (d Dialect) Name() string { return d.name }

// IsSQLite 只有 SQLite 是单文件本地库：WAL、PRAGMA、整表重建等行为都只对它成立。
func (d Dialect) IsSQLite() bool { return d.name == DriverSQLite }

// IsMySQL 覆盖 MySQL 与 MariaDB：ON DUPLICATE KEY UPDATE、无 IF NOT EXISTS 索引、
// 小数除法、IN 子查询不支持 LIMIT 这些都是两者共有的。
func (d Dialect) IsMySQL() bool { return d.name == DriverMySQL }

// dialectOf 从 GORM 句柄反查方言。各调用点本就持有 *gorm.DB，无需额外传参。
func dialectOf(db *gorm.DB) Dialect { return Dialect{name: db.Dialector.Name()} }

// Concat 拼字符串表达式：MySQL 用 CONCAT()，SQLite / Postgres 用 ||。
func (d Dialect) Concat(parts ...string) string {
	if d.IsMySQL() {
		return "CONCAT(" + strings.Join(parts, ", ") + ")"
	}
	return strings.Join(parts, " || ")
}

// ConflictUpdatePrefix 返回「冲突则更新」的引导串：
//
//	sqlite / postgres → ON CONFLICT(<keyCols>) DO UPDATE SET
//	mysql             → ON DUPLICATE KEY UPDATE
//
// 后面的 SET 子句两边写法一致，因此调用方只需拼一次列清单。
func (d Dialect) ConflictUpdatePrefix(keyCols []string) string {
	if d.IsMySQL() {
		return "ON DUPLICATE KEY UPDATE "
	}
	return "ON CONFLICT(" + strings.Join(keyCols, ", ") + ") DO UPDATE SET "
}

// ConflictIgnoreTail 返回「冲突则保留原行」的尾巴。SQLite / Postgres 用 DO NOTHING；
// MySQL 没有对应关键字，用一个自赋值达成同样的空操作——比 INSERT IGNORE 精确，
// 后者会把「数据超长」之类的错误一并吞成警告。
func (d Dialect) ConflictIgnoreTail(keyCols []string) string {
	if d.IsMySQL() {
		return "ON DUPLICATE KEY UPDATE " + keyCols[0] + " = " + keyCols[0]
	}
	return "ON CONFLICT(" + strings.Join(keyCols, ", ") + ") DO NOTHING"
}

// WALCheckpoint 大删除后回收日志文件。只有 SQLite 有 WAL 需要 checkpoint；
// 远程库的空间回收交给 DBA（MySQL 的 redo/binlog、Postgres 的 autovacuum）。
func (d Dialect) WALCheckpoint(db *gorm.DB) {
	if !d.IsSQLite() {
		return
	}
	db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
}

// poolDefaults 连接池默认值。SQLite 是单文件写串行，连接开多了只会互相等锁；
// 远程库按常规 Web 服务的并发量给。
func (d Dialect) poolDefaults() (maxOpen, maxIdle int) {
	if d.IsSQLite() {
		return 4, 2
	}
	return 20, 10
}

// contentLogDDL 建 content_log 的语句（按序执行）。不加进 AutoMigrate：SQLite 改列会整表重建，
// content_log 正文大、WAL 大时启动会卡死。因此这里手写 DDL，且必须逐方言写全列类型——
// MySQL 的 TEXT/LONGTEXT 不能带 DEFAULT，索引也不支持 IF NOT EXISTS（只能写进建表语句里），
// Postgres 的 TEXT 无长度上限、索引支持 IF NOT EXISTS。
func (d Dialect) contentLogDDL() []string {
	switch {
	case d.IsMySQL():
		return []string{`
CREATE TABLE IF NOT EXISTS content_log (
  request_id varchar(64) NOT NULL,
  route varchar(191) NOT NULL DEFAULT '',
  client_request_headers text NOT NULL,
  client_request_body longtext NOT NULL,
  request_url varchar(512) NOT NULL DEFAULT '',
  request_headers text NOT NULL,
  request_body longtext NOT NULL,
  response_headers text NOT NULL,
  response_body longtext NOT NULL,
  created_at bigint DEFAULT NULL,
  PRIMARY KEY (request_id),
  KEY idx_cl_time (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`}
	case d.name == DriverPostgres:
		return []string{`
CREATE TABLE IF NOT EXISTS content_log (
  request_id varchar(64) PRIMARY KEY,
  route varchar(191) NOT NULL DEFAULT '',
  client_request_headers text NOT NULL,
  client_request_body text NOT NULL,
  request_url varchar(512) NOT NULL DEFAULT '',
  request_headers text NOT NULL,
  request_body text NOT NULL,
  response_headers text NOT NULL,
  response_body text NOT NULL,
  created_at bigint
)`, `CREATE INDEX IF NOT EXISTS idx_cl_time ON content_log(created_at)`}
	default:
		return []string{`
CREATE TABLE IF NOT EXISTS content_log (
  request_id TEXT PRIMARY KEY,
  route TEXT NOT NULL,
  client_request_headers TEXT NOT NULL DEFAULT '',
  client_request_body TEXT NOT NULL DEFAULT '',
  request_url TEXT NOT NULL DEFAULT '',
  request_headers TEXT NOT NULL DEFAULT '',
  request_body TEXT NOT NULL DEFAULT '',
  response_headers TEXT NOT NULL DEFAULT '',
  response_body TEXT NOT NULL DEFAULT '',
  created_at INTEGER
)`, `CREATE INDEX IF NOT EXISTS idx_cl_time ON content_log(created_at)`}
	}
}

// backfillDay 回填日聚合时用的「本地日历日」取值方式：SQL 片段 + 参数 + 取值折算函数。
type backfillDay struct {
	expr string
	args []any
	// normalize 把查询返回的原始值折算成 yyyymmdd（与 Store.DayKey 同口径）。
	normalize func(int64) int64
}

// backfillDay 返回把 unix 秒列折成本地日历日的表达式。
//
// SQLite 直接用 strftime(..., 'localtime')：逐行按运行进程的本地时区换算，含夏令时。
// MySQL / Postgres 没有等价的「进程本地时区」概念——FROM_UNIXTIME 与 to_timestamp 都跟随会话时区，
// 而会话时区与进程时区未必一致（远程库尤其如此）。改按启动时刻的固定偏移平移成「本地日序号」，
// 再由 normalize 折回 yyyymmdd。固定偏移意味着跨夏令时切换的历史行可能偏一小时，
// 只在恰好跨越零点时改变归属日；而回填只在启动时跑一次、增量写入的日期由 Go 侧 DayKey 现算，
// 影响面可以接受。
func (d Dialect) backfillDay(col string) backfillDay {
	date := "CAST(strftime('%Y', " + col + ", 'unixepoch', 'localtime') AS INTEGER) * 10000" +
		" + CAST(strftime('%m', " + col + ", 'unixepoch', 'localtime') AS INTEGER) * 100" +
		" + CAST(strftime('%d', " + col + ", 'unixepoch', 'localtime') AS INTEGER)"
	if d.IsSQLite() {
		return backfillDay{expr: date, normalize: func(raw int64) int64 { return raw }}
	}
	_, offset := time.Now().Zone()
	div := " / "
	if d.IsMySQL() {
		div = " DIV "
	}
	// 日序号 = (unix 秒 + 本地偏移) / 86400；raw*86400 - offset 即该本地日零点的 epoch 秒，
	// 再按本地时区取日历日就是原始 yyyymmdd（time.Unix 默认返回 Local）。
	return backfillDay{
		expr: "(" + col + " + ?)" + div + "86400",
		args: []any{int64(offset)},
		normalize: func(raw int64) int64 {
			return DayKey(raw*86400 - int64(offset))
		},
	}
}

// localCalendar 把 unix 秒列折成进程本地时区的日历键。
//
// SQLite 用 strftime(..., 'localtime')，逐行按运行进程的本地时区换算，含夏令时。
// MySQL / Postgres 没有「进程本地时区」：会话时区与进程时区未必一致，所以按调用时刻的
// 固定偏移平移后再取日历。固定偏移意味着跨夏令时的历史行可能偏一小时，只在恰好跨越零点时
// 改变归属日，与 backfillDay 同一取舍。返回的表达式产出 yyyymmdd 或 yyyymm，参数由
// LocalCalendarArgs 给出，调用方把它放在其余绑定参数之前。
func (d Dialect) localCalendar(col string, withDay bool) (string, []any) {
	parts := []string{"%Y", "%m"}
	if withDay {
		parts = append(parts, "%d")
	}
	if d.IsSQLite() {
		expr := ""
		weight := 1
		for i := len(parts) - 1; i >= 1; i-- {
			weight *= 100
		}
		for _, part := range parts {
			term := "CAST(strftime('" + part + "', " + col + ", 'unixepoch', 'localtime') AS INTEGER)"
			if weight > 1 {
				term += " * " + strconv.Itoa(weight)
			}
			if expr != "" {
				expr += " + "
			}
			expr += term
			weight /= 100
		}
		return expr, nil
	}
	_, offset := time.Now().Zone()
	shifted := "(" + col + " + ?)"
	var expr string
	if d.IsMySQL() {
		base := "FROM_UNIXTIME(" + shifted + ")"
		expr = "YEAR(" + base + ") * 100"
		if withDay {
			expr = "YEAR(" + base + ") * 10000 + MONTH(" + base + ") * 100 + DAY(" + base + ")"
		} else {
			expr += " + MONTH(" + base + ")"
		}
	} else {
		base := "to_timestamp(" + shifted + ") AT TIME ZONE 'UTC'"
		expr = "EXTRACT(YEAR FROM " + base + ")::int * 100"
		if withDay {
			expr = "EXTRACT(YEAR FROM " + base + ")::int * 10000 + EXTRACT(MONTH FROM " + base + ")::int * 100 + EXTRACT(DAY FROM " + base + ")::int"
		} else {
			expr += " + EXTRACT(MONTH FROM " + base + ")::int"
		}
	}
	return expr, []any{int64(offset)}
}

// LocalDayExpr 返回把 unix 秒列折成本地 yyyymmdd 的 SQL 片段。
func (d Dialect) LocalDayExpr(col string) string {
	expr, _ := d.localCalendar(col, true)
	return expr
}

// LocalMonthExpr 返回把 unix 秒列折成本地 yyyymm 的 SQL 片段。
func (d Dialect) LocalMonthExpr(col string) string {
	expr, _ := d.localCalendar(col, false)
	return expr
}

// LocalCalendarArgs 返回 LocalDayExpr / LocalMonthExpr 需要的绑定参数（SQLite 为空）。
// 两个表达式的参数个数相同，调用方按实际使用的那一个取一次即可。
func (d Dialect) LocalCalendarArgs() []any {
	_, args := d.localCalendar("created_at", true)
	return args
}

// BucketSQL 把 unix 秒列按 bucket 秒向下取整到桶起点。
//
// 写成 col - (col % ?) 而不是 (col / ?) * ?：MySQL 的 "/" 是小数除法，
// 同一表达式在三个后端分别得到整数 / 整数 / numeric，扫进 int64 时行为不一；
// "%" 取模在 sqlite / mysql / postgres 上都返回整数，而且只需绑定一个参数。
// created_at 恒为非负，不必考虑取模对负数取整方向的差异。
func BucketSQL(col string) string {
	return col + " - (" + col + " % ?)"
}

// ConcatSQL 供 api 层拼统计 SQL 时取方言正确的字符串拼接表达式。
func ConcatSQL(db *gorm.DB, parts ...string) string {
	return dialectOf(db).Concat(parts...)
}

// Anchor 数据库目标的实例标识：一个数据库就是一个实例。
//
// SQLite 用数据库文件绝对路径（沿用既有行为，PID 文件落在数据库同目录）；
// 远程库用 driver://host:port/dbname，**不含任何凭据**——这个串会进入 PID 文件名与开机自启
// 实例名（进而进入 unit/plist 文件名），绝不能带上密码。解析不出无凭据形式时退回 DSN 哈希。
func Anchor(driver, path, dsn string) string {
	name, err := NormalizeDriver(driver)
	if err != nil {
		// 非法驱动由 OpenWith 报错；这里只需给出稳定标识，不放大问题。
		name = DriverSQLite
	}
	if name == DriverSQLite {
		abs, aerr := filepath.Abs(path)
		if aerr != nil {
			return filepath.Clean(path)
		}
		return filepath.Clean(abs)
	}
	hint, ok := dsnHostHint(name, dsn)
	if !ok {
		hint = "sha256-" + shortHash(dsn)
	}
	return name + "://" + hint
}

// dsnHostHint 从连接串里取出「host:port/dbname」部分，失败返回 false。
func dsnHostHint(driver, dsn string) (string, bool) {
	switch driver {
	case DriverMySQL:
		cfg, err := mysqldriver.ParseDSN(dsn)
		if err != nil || cfg.DBName == "" {
			return "", false
		}
		addr := cfg.Addr
		if addr == "" {
			addr = "localhost:3306"
		}
		return addr + "/" + cfg.DBName, true
	case DriverPostgres:
		// URL 形式：postgres://user:pass@host:port/db?sslmode=...
		if u, err := url.Parse(dsn); err == nil && u.Host != "" {
			db := strings.TrimPrefix(u.Path, "/")
			if db == "" {
				return "", false
			}
			return u.Host + "/" + db, true
		}
		// keyword/value 形式：host=... port=... dbname=... password=...
		kv := parseKeywordDSN(dsn)
		db := kv["dbname"]
		if db == "" {
			return "", false
		}
		host := kv["host"]
		if host == "" {
			host = "localhost"
		}
		if p := kv["port"]; p != "" {
			host += ":" + p
		}
		return host + "/" + db, true
	}
	return "", false
}

// parseKeywordDSN 解析 Postgres 的 keyword/value 连接串（libpq 形式）。
// 只取出需要的键，password 一律不进入结果。
func parseKeywordDSN(dsn string) map[string]string {
	out := map[string]string{}
	for _, field := range strings.Fields(dsn) {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), "'\"")
	}
	return out
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}
