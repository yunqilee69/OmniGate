package store

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestOpenMigratesLegacyModelKeyWeight(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-model-key.db")
	raw, err := gorm.Open(sqlite.Open(path+"?_pragma=busy_timeout(5000)&mode=rwc"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if err := raw.Exec(`
CREATE TABLE model_key (
  model_id INTEGER NOT NULL,
  key_id INTEGER NOT NULL,
  PRIMARY KEY (model_id, key_id)
)`).Error; err != nil {
		t.Fatalf("create legacy model_key: %v", err)
	}
	if err := raw.Exec(`INSERT INTO model_key (model_id, key_id) VALUES (1, 11), (1, 12)`).Error; err != nil {
		t.Fatalf("seed legacy bindings: %v", err)
	}
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if !st.DB.Migrator().HasColumn(&ModelKey{}, "weight") {
		t.Fatal("weight column missing after Open")
	}
	var rows []ModelKey
	if err := st.DB.Order("key_id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("legacy rows lost: %d", len(rows))
	}
	for _, mk := range rows {
		if mk.Weight != 1 {
			t.Fatalf("legacy weight must default to 1, got %+v", mk)
		}
	}
}
