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
	if err := migratePoolsAway(db); err != nil {
		return nil, fmt.Errorf("migrate key pools away: %w", err)
	}
	if err := migrateModelKeyWeight(db); err != nil {
		return nil, fmt.Errorf("migrate model_key weight: %w", err)
	}
	// virtual_key 的告警列同样走显式 ALTER：表虽小，但热路径上的表宁可不动整表重建。
	if err := migrateVKAlertState(db); err != nil {
		return nil, fmt.Errorf("migrate virtual_key alert state: %w", err)
	}
	// model 的通知去重列同理：AutoMigrate 改列在 SQLite 上会整表重建。
	if err := migrateModelNotifiedStatus(db); err != nil {
		return nil, fmt.Errorf("migrate model notified status: %w", err)
	}
	// vk_rate_limits（旧版 DB 落库限流计数）已废弃：限流改为进程内固定分钟窗口，
	// 见 internal/api/vk_limiter.go；表中数据无消费方，直接删除。
	if err := dropLegacyVKRateLimits(db); err != nil {
		return nil, fmt.Errorf("drop legacy vk_rate_limits: %w", err)
	}
	// content_log 走手工迁移：GORM AutoMigrate 对 SQLite 改列会整表重建，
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
	if err := normalizeVKAllowedRoutes(db); err != nil {
		return nil, fmt.Errorf("normalize vk allowed_routes: %w", err)
	}
	if err := migrateEndpointColumn(db); err != nil {
		return nil, fmt.Errorf("migrate endpoint column: %w", err)
	}
	if err := migrateProtocolRenameAndFields(db); err != nil {
		return nil, fmt.Errorf("migrate protocol rename and fields: %w", err)
	}
	if err := migrateErrorCodeRename(db); err != nil {
		return nil, fmt.Errorf("migrate error_code rename: %w", err)
	}
	if err := migrateBillingModes(db); err != nil {
		return nil, fmt.Errorf("migrate billing modes: %w", err)
	}
	st := &Store{DB: db, Path: path}
	st.reclaimPending()
	return st, nil
}

// dropLegacyVKRateLimits 删除旧版 DB 落库限流计数表（幂等；新库无此表直接跳过）。
func dropLegacyVKRateLimits(db *gorm.DB) error {
	if !db.Migrator().HasTable("vk_rate_limits") {
		return nil
	}
	return db.Migrator().DropTable("vk_rate_limits")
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

func migrateEndpointColumn(db *gorm.DB) error {
	if db.Migrator().HasColumn(&Route{}, "endpoint") {
		return nil
	}
	if err := db.Exec(`ALTER TABLE route ADD COLUMN endpoint TEXT NOT NULL DEFAULT 'chat'`).Error; err != nil {
		return err
	}
	return db.Exec(`UPDATE route SET endpoint = 'chat' WHERE endpoint = ''`).Error
}

// migrateProtocolRenameAndFields 添加 api_path 和 body_override 字段，并重命名协议和端点值
func migrateProtocolRenameAndFields(db *gorm.DB) error {
	// 添加 api_path 到 model 表
	if !db.Migrator().HasColumn(&Model{}, "api_path") {
		if err := db.Exec(`ALTER TABLE model ADD COLUMN api_path VARCHAR(512) NOT NULL DEFAULT ''`).Error; err != nil {
			return err
		}
	}
	// 添加 body_override 到 model 表
	if !db.Migrator().HasColumn(&Model{}, "body_override") {
		if err := db.Exec(`ALTER TABLE model ADD COLUMN body_override TEXT NOT NULL DEFAULT ''`).Error; err != nil {
			return err
		}
	}
	// 添加 body_override 到 route 表
	if !db.Migrator().HasColumn(&Route{}, "body_override") {
		if err := db.Exec(`ALTER TABLE route ADD COLUMN body_override TEXT NOT NULL DEFAULT ''`).Error; err != nil {
			return err
		}
	}

	// 重命名 model 表的协议值: openai → completions, anthropic → messages
	if err := db.Exec(`UPDATE model SET protocol = 'completions' WHERE protocol = 'openai'`).Error; err != nil {
		return err
	}
	if err := db.Exec(`UPDATE model SET protocol = 'messages' WHERE protocol = 'anthropic'`).Error; err != nil {
		return err
	}

	// 重命名 route 表的端点值: chat → completions
	if err := db.Exec(`UPDATE route SET endpoint = 'completions' WHERE endpoint = 'chat'`).Error; err != nil {
		return err
	}

	return nil
}

// migratePoolsAway 把旧版“密钥池”结构迁移为模型直绑密钥：
// api_key.provider_id 从池回填，model_pool×池内 key 展开 成 model_key，然后删除池相关表。
// 幂等：新库（无 key_pool 表）直接跳过。
func migratePoolsAway(db *gorm.DB) error {
	if !db.Migrator().HasTable("key_pool") {
		return nil
	}
	if db.Migrator().HasColumn(&ApiKey{}, "provider_id") {
		if err := db.Exec(`UPDATE api_key SET provider_id = (
			SELECT provider_id FROM key_pool WHERE key_pool.id = api_key.pool_id
		) WHERE provider_id IS NULL OR provider_id = 0`).Error; err != nil {
			return err
		}
	} else {
		if err := db.Exec(`ALTER TABLE api_key ADD COLUMN provider_id INTEGER`).Error; err != nil {
			return err
		}
		if err := db.Exec(`UPDATE api_key SET provider_id = (
			SELECT provider_id FROM key_pool WHERE key_pool.id = api_key.pool_id
		)`).Error; err != nil {
			return err
		}
	}
	if db.Migrator().HasTable("model_pool") {
		if err := db.Exec(`CREATE TABLE IF NOT EXISTS model_key (
				model_id INTEGER NOT NULL, key_id INTEGER NOT NULL, weight INTEGER NOT NULL DEFAULT 1, PRIMARY KEY (model_id, key_id)
			)`).Error; err != nil {
			return err
		}
		if err := db.Exec(`INSERT OR IGNORE INTO model_key (model_id, key_id)
			SELECT DISTINCT mp.model_id, k.id
			FROM model_pool mp
			JOIN key_pool p ON p.id = mp.pool_id
			JOIN api_key k ON k.pool_id = p.id`).Error; err != nil {
			return err
		}
		if err := db.Exec(`DROP TABLE model_pool`).Error; err != nil {
			return err
		}
	}
	return db.Exec(`DROP TABLE key_pool`).Error
}

// migrateModelKeyWeight 给历史 model_key 表补权重列。复合主键表走显式 ALTER，
// 避免部分 SQLite 驱动 AutoMigrate 整表重建。新库由建表/AutoMigrate 带上该列。
func migrateModelKeyWeight(db *gorm.DB) error {
	if !db.Migrator().HasTable("model_key") {
		return nil
	}
	if db.Migrator().HasColumn(&ModelKey{}, "weight") {
		return nil
	}
	return db.Exec(`ALTER TABLE model_key ADD COLUMN weight INTEGER NOT NULL DEFAULT 1`).Error
}

// migrateVKAlertState 给历史 virtual_key 表补软配额告警三列。幂等：列已存在直接跳过。
// 放在 AutoMigrate 之前，保证老库不会因为改列而触发整表重建。
func migrateVKAlertState(db *gorm.DB) error {
	if !db.Migrator().HasTable(&VirtualKey{}) {
		return nil
	}
	for _, c := range [][2]string{
		{"warn_threshold_pct", `ALTER TABLE virtual_key ADD COLUMN warn_threshold_pct INTEGER NOT NULL DEFAULT 0`},
		{"notified_level", `ALTER TABLE virtual_key ADD COLUMN notified_level INTEGER NOT NULL DEFAULT 0`},
		{"notified_at", `ALTER TABLE virtual_key ADD COLUMN notified_at INTEGER NOT NULL DEFAULT 0`},
	} {
		if db.Migrator().HasColumn(&VirtualKey{}, c[0]) {
			continue
		}
		if err := db.Exec(c[1]).Error; err != nil {
			return err
		}
	}
	return nil
}

// migrateModelNotifiedStatus 给历史 model 表补通知去重列。幂等：列已存在直接跳过。
// 与 virtual_key 同理放在 AutoMigrate 之前，避免改列触发 SQLite 整表重建。
func migrateModelNotifiedStatus(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Model{}) {
		return nil
	}
	if db.Migrator().HasColumn(&Model{}, "notified_status") {
		return nil
	}
	return db.Exec(`ALTER TABLE model ADD COLUMN notified_status TEXT NOT NULL DEFAULT ''`).Error
}

// migrateContentLog 建表或给旧表补列。不加进 AutoMigrate：
// glebarez/sqlite 改列会 recreateTable，content_log 正文大、WAL 大时启动会卡死。
func migrateContentLog(db *gorm.DB) error {
	if !db.Migrator().HasTable(&ContentLog{}) {
		if err := db.Exec(`
CREATE TABLE content_log (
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
	type col struct {
		name string
		ddl  string
	}
	for _, c := range []col{
		{"request_url", `ALTER TABLE content_log ADD COLUMN request_url TEXT NOT NULL DEFAULT ''`},
		{"request_headers", `ALTER TABLE content_log ADD COLUMN request_headers TEXT NOT NULL DEFAULT ''`},
		{"response_headers", `ALTER TABLE content_log ADD COLUMN response_headers TEXT NOT NULL DEFAULT ''`},
		{"client_request_headers", `ALTER TABLE content_log ADD COLUMN client_request_headers TEXT NOT NULL DEFAULT ''`},
		{"client_request_body", `ALTER TABLE content_log ADD COLUMN client_request_body TEXT NOT NULL DEFAULT ''`},
	} {
		if db.Migrator().HasColumn(&ContentLog{}, c.name) {
			continue
		}
		if err := db.Exec(c.ddl).Error; err != nil {
			return err
		}
	}
	return db.Exec(`CREATE INDEX IF NOT EXISTS idx_cl_time ON content_log(created_at)`).Error
}

// migrateErrorCodeRename 把历史缩写错误码改成可读全称。幂等：新库无旧值则 0 行更新。
func migrateErrorCodeRename(db *gorm.DB) error {
	renames := [][2]string{
		{"conn", "connection_failed"},
		{"all_backends", "all_backends_unavailable"},
		{"read_error", "read_failed"},
		{"protocol_convert_error", "protocol_convert_failed"},
		{"convert_error", "response_convert_failed"},
		{"marshal_error", "marshal_failed"},
		{"bad_url", "bad_upstream_url"},
	}
	tables := []string{"request_log", "request_attempt"}
	for _, table := range tables {
		if !db.Migrator().HasTable(table) {
			continue
		}
		for _, pair := range renames {
			if err := db.Exec(`UPDATE `+table+` SET error_code = ? WHERE error_code = ?`, pair[1], pair[0]).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// migrateBillingModes 归一历史计费模式：audio_second/char 已移除，不迁移会落入
// token 分支——模型若残留 input/output 价（旧表单 preserve 会一并保存），STT/TTS
// 流量会被按 token 误计费；且该值已不是管理台合法选项，UI 回显错乱。统一改为
// per_call（按次，语义同为按使用计），价格由用户在管理台补配。幂等：无旧值则 0 行更新。
func migrateBillingModes(db *gorm.DB) error {
	if !db.Migrator().HasTable("model") {
		return nil
	}
	if err := db.Exec(`UPDATE model SET billing_mode = 'per_call' WHERE billing_mode IN ('audio_second', 'char')`).Error; err != nil {
		return fmt.Errorf("normalize billing_mode: %w", err)
	}
	return nil
}
