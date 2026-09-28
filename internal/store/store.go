package store

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// Store 包装 GORM DB 句柄。
type Store struct {
	DB   *gorm.DB
	Path string // Open 时记录的数据库文件路径，供管理 API 查询当前实例身份
}

// Open 打开（必要时创建）SQLite 数据库并执行迁移。
//
// synchronous=NORMAL：WAL 模式下提交不再逐条 fsync（仅 checkpoint 时落盘），
// 进程崩溃不丢已提交事务，仅断电可能丢最近若干提交——对本地统计库是可接受的取舍，
// 高并发写入路径上这一项消除的是每请求多次 fsync 的最大开销。
func Open(path string) (*Store, error) {
	db, err := gorm.Open(sqlite.Open(path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)&mode=rwc"), &gorm.Config{
		Logger:         logger.Default.LogMode(logger.Silent),
		NamingStrategy: schema.NamingStrategy{SingularTable: true},
	})
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(4)
	}
	// content_log 走手工建表：GORM AutoMigrate 对 SQLite 改列会整表重建，
	// 正文表 + 大 WAL 会把启动卡死（start.sh 15s 健康检查失败）。
	if err := migrateContentLog(db); err != nil {
		return nil, fmt.Errorf("migrate content_log: %w", err)
	}
	if err := db.AutoMigrate(
		&Provider{}, &ApiKey{}, &Model{}, &ModelKey{}, &ModelKeyBan{},
		&Route{}, &RouteTarget{}, &AppConfig{}, &RequestLog{}, &RequestAttempt{},
		&RequestLogDaily{},
		&VirtualKey{}, &VideoTask{},
		&MCPBackend{}, &RouteMcpTarget{},
		&NotifyChannel{}, &Notification{},
	); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	st := &Store{DB: db, Path: path}
	st.reclaimPending()
	return st, nil
}

// Close 关闭底层连接池(同时触发 WAL checkpoint 并清理 -wal/-shm 副产物)。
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
// content_log 正文大、WAL 大时启动会卡死。
func migrateContentLog(db *gorm.DB) error {
	if err := db.Exec(`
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
)`).Error; err != nil {
		return err
	}
	return db.Exec(`CREATE INDEX IF NOT EXISTS idx_cl_time ON content_log(created_at)`).Error
}
