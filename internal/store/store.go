package store

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/glebarez/sqlite"
	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// Store 包装 GORM DB 句柄。
type Store struct {
	DB     *gorm.DB
	Driver string // sqlite | mysql | postgres
	Path   string // SQLite 数据库文件路径；远程库为空
	DSN    string // MySQL/Postgres 连接串；SQLite 为空

	anchor string
}

// dialect 当前连接的方言。冲突子句等方言差异都从这里取，业务代码不自己分支。
func (s *Store) dialect() Dialect { return Dialect{name: s.Driver} }

// Config 打开数据库所需的参数（由启动层配置映射而来，与 YAML 解耦便于测试）。
type Config struct {
	Driver string // sqlite（默认）| mysql | postgres
	Path   string // SQLite 数据库文件路径
	DSN    string // MySQL/Postgres 连接串

	// InitSQLFiles / InitSQLInline 在连接建立之后、建表迁移之前自动执行，可用来建库、
	// 建扩展、预置数据。文件按给出顺序执行，内联片段最后执行。
	InitSQLFiles  []string
	InitSQLInline string

	// 连接池上限；为 0 时按驱动取默认值（SQLite 4/2，远程库 20/10）。
	MaxOpenConns int
	MaxIdleConns int
	// ConnMaxLifetime 连接最长存活时间，0 表示不限制。
	ConnMaxLifetime time.Duration
}

// Open 打开（必要时创建）默认的 SQLite 数据库并执行迁移。本地默认路径与测试走这个入口。
func Open(path string) (*Store, error) {
	return OpenWith(Config{Driver: DriverSQLite, Path: path})
}

// OpenWith 按驱动打开数据库，并执行初始化 SQL 与建表迁移。
//
// SQLite 的 synchronous=NORMAL：WAL 模式下提交不再逐条 fsync（仅 checkpoint 时落盘），
// 进程崩溃不丢已提交事务，仅断电可能丢最近若干提交——对本地统计库是可接受的取舍，
// 高并发写入路径上这一项消除的是每请求多次 fsync 的最大开销。这些 PRAGMA 是 SQLite 专有，
// 远程库的连接行为由 DSN 决定。
func OpenWith(cfg Config) (*Store, error) {
	driver, err := NormalizeDriver(cfg.Driver)
	if err != nil {
		return nil, err
	}
	d := Dialect{name: driver}
	dialector, err := dialectorFor(d, cfg)
	if err != nil {
		return nil, err
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger:         logger.Default.LogMode(logger.Silent),
		NamingStrategy: schema.NamingStrategy{SingularTable: true},
	})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", driver, err)
	}
	if sqlDB, err := db.DB(); err == nil {
		maxOpen, maxIdle := d.poolDefaults()
		if cfg.MaxOpenConns > 0 {
			maxOpen = cfg.MaxOpenConns
		}
		if cfg.MaxIdleConns > 0 {
			maxIdle = cfg.MaxIdleConns
		}
		sqlDB.SetMaxOpenConns(maxOpen)
		sqlDB.SetMaxIdleConns(maxIdle)
		if cfg.ConnMaxLifetime > 0 {
			sqlDB.SetConnMaxLifetime(cfg.ConnMaxLifetime)
		}
	}

	// 初始化 SQL 先于迁移：它要负责的正是「迁移之前就该存在的东西」（库、扩展、Schema）。
	// 失败路径必须显式关闭连接池：Windows 上残留的 SQLite 句柄会锁住数据库文件，
	// 任何后续清理（测试 TempDir、用户删库重试）都会报「文件被占用」。
	if err := runInitSQL(db, d, cfg.InitSQLFiles, cfg.InitSQLInline); err != nil {
		if sqlDB, cerr := db.DB(); cerr == nil {
			sqlDB.Close()
		}
		return nil, err
	}
	// content_log 走手工建表：GORM AutoMigrate 对 SQLite 改列会整表重建，
	// 正文表 + 大 WAL 会把启动卡死（start.sh 15s 健康检查失败）。
	if err := migrateContentLog(db, d); err != nil {
		if sqlDB, cerr := db.DB(); cerr == nil {
			sqlDB.Close()
		}
		return nil, fmt.Errorf("migrate content_log: %w", err)
	}
	if err := db.AutoMigrate(
		&Provider{}, &ApiKey{}, &Model{}, &ModelKey{}, &ModelKeyBan{},
		&Route{}, &RouteTarget{}, &AppConfig{}, &RequestLog{}, &RequestAttempt{},
		&RequestLogDaily{},
		&VirtualKey{}, &VideoTask{},
		&MCPBackend{}, &RouteMcpTarget{},
		&NotifyChannel{}, &Notification{}, &NotificationRead{},
	); err != nil {
		if sqlDB, cerr := db.DB(); cerr == nil {
			sqlDB.Close()
		}
		return nil, fmt.Errorf("migrate: %w", err)
	}

	st := &Store{
		DB:     db,
		Driver: driver,
		Path:   cfg.Path,
		DSN:    cfg.DSN,
		anchor: Anchor(driver, cfg.Path, cfg.DSN),
	}
	// 已读从事实表拆到 notification_read 之后，旧库的 read_at 还在。搬到管理台受众再删列，
	// 否则升级一次就把管理员已经读过的通知全部重新点亮。门户此前没有自己的已读，无需搬。
	if err := st.migrateNotificationReads(); err != nil {
		if sqlDB, cerr := db.DB(); cerr == nil {
			sqlDB.Close()
		}
		return nil, fmt.Errorf("migrate notification reads: %w", err)
	}
	// 禁用行在加入 origin 列之前就存在。旧版手动禁用的 reason 是固定文案，据此回填，
	// 否则升级后这些行会被当成 auto，定时探测可能把管理员的手动禁用解掉。
	if err := st.migrateBanOrigin(); err != nil {
		if sqlDB, cerr := db.DB(); cerr == nil {
			sqlDB.Close()
		}
		return nil, fmt.Errorf("migrate ban origin: %w", err)
	}
	st.reclaimPending()
	return st, nil
}

// dialectorFor 按驱动构造 GORM 方言。三种库的 DSN 语义不同，缺参数在这里尽早报错，
// 而不是等 GORM 抛一个含糊的连接失败。
func dialectorFor(d Dialect, cfg Config) (gorm.Dialector, error) {
	switch d.name {
	case DriverSQLite:
		if cfg.Path == "" {
			return nil, fmt.Errorf("sqlite 需要 database.path（数据库文件路径）")
		}
		return sqlite.Open(cfg.Path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)&mode=rwc"), nil
	case DriverMySQL:
		if cfg.DSN == "" {
			return nil, fmt.Errorf("mysql 需要 database.dsn（连接串）")
		}
		// DefaultStringSize：未声明 size 的 string 字段落 varchar(191) 而非 longtext。
		// MySQL 的 TEXT 列既不能带 DEFAULT 也不能进索引，缺省成 varchar 后
		// VirtualKey.key_value 这类带唯一索引的列才能直接用。
		return mysqldriver.New(mysqldriver.Config{DSN: cfg.DSN, DefaultStringSize: 191}), nil
	case DriverPostgres:
		if cfg.DSN == "" {
			return nil, fmt.Errorf("postgres 需要 database.dsn（连接串）")
		}
		return postgres.Open(cfg.DSN), nil
	}
	return nil, fmt.Errorf("不支持的数据库类型 %q", d.name)
}

// Anchor 实例标识（一个数据库一个实例），用于 PID 文件与开机自启实例名。
func (s *Store) Anchor() string { return s.anchor }

// Close 关闭底层连接池。SQLite 同时触发 WAL checkpoint 并清理 -wal/-shm 副产物；
// 未关闭的句柄在 Windows 上会阻止 t.TempDir 与数据目录删除。
func (s *Store) Close() error {
	sqlDB, err := s.DB.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// reclaimPending 把崩溃遗留的 pending 行改成 error。
// 进程重启后这些行永远不会被 SettleRequest 收尾；不入日聚合、也不结算 VK。
func (s *Store) reclaimPending() {
	now := time.Now().Unix()
	res := s.DB.Model(&RequestLog{}).
		Where("status = ?", "pending").
		Updates(map[string]any{
			"status":     "error",
			"error_code": "interrupted",
			"total_ms":   gorm.Expr("CASE WHEN created_at > 0 THEN (? - created_at) * 1000 ELSE 0 END", now),
		})
	if res.Error != nil {
		slog.Warn("reclaim pending request_log failed", "err", res.Error)
		return
	}
	if res.RowsAffected > 0 {
		slog.Info("reclaimed leftover pending request_log rows", "count", res.RowsAffected)
	}
}

// migrateContentLog 建表。不加进 AutoMigrate：glebarez/sqlite 改列会 recreateTable，
// content_log 正文大、WAL 大时启动会卡死。列定义按方言给，见 Dialect.contentLogDDL。
func migrateContentLog(db *gorm.DB, d Dialect) error {
	for _, stmt := range d.contentLogDDL() {
		if err := db.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}
