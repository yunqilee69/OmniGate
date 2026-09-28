package store

import (
	"path/filepath"
	"testing"
)

func TestOpenCreatesContentLogOnFreshDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open fresh db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if !st.DB.Migrator().HasTable(&ContentLog{}) {
		t.Fatal("content_log missing on fresh db")
	}
	for _, col := range []string{"client_request_headers", "client_request_body", "request_url", "request_headers", "request_body", "response_headers", "response_body"} {
		if !st.DB.Migrator().HasColumn(&ContentLog{}, col) {
			t.Fatalf("column %s missing on fresh db", col)
		}
	}
	row := ContentLog{RequestID: "n1", Route: "r", ClientRequestBody: `{"a":1}`, RequestBody: `{"b":2}`, ResponseBody: `{"c":3}`}
	if err := st.DB.Create(&row).Error; err != nil {
		t.Fatalf("insert: %v", err)
	}
}
