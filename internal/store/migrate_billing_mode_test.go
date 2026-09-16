package store

import (
	"testing"
)

// TestMigrateBillingModes 旧库的 audio_second/char 计费模式必须归一为 per_call：
// 两种模式已删除，不迁移会按 token 分支误计费，且不再是管理台合法选项。幂等：跑两遍结果一致。
func TestMigrateBillingModes(t *testing.T) {
	st, err := Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	p := Provider{Name: "prov", BaseURL: "https://x", TimeoutMs: 5000}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	models := []Model{
		{ProviderID: p.ID, Name: "stt-legacy", Type: "stt", Protocol: "completions", BillingMode: "audio_second"},
		{ProviderID: p.ID, Name: "tts-legacy", Type: "tts", Protocol: "completions", BillingMode: "char"},
		{ProviderID: p.ID, Name: "chat-token", Type: "chat", Protocol: "completions", BillingMode: "token", InputPrice: 1, OutputPrice: 2},
		{ProviderID: p.ID, Name: "video-percall", Type: "video", Protocol: "completions", BillingMode: "per_call", PerCallPrice: 4},
	}
	for i := range models {
		if err := st.DB.Create(&models[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := migrateBillingModes(st.DB); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := migrateBillingModes(st.DB); err != nil {
		t.Fatalf("migrate twice: %v", err)
	}

	want := map[string]string{
		"stt-legacy":    "per_call",
		"tts-legacy":    "per_call",
		"chat-token":    "token",
		"video-percall": "per_call",
	}
	var got []Model
	if err := st.DB.Find(&got).Error; err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("model count %d, want %d", len(got), len(want))
	}
	for _, m := range got {
		if m.BillingMode != want[m.Name] {
			t.Errorf("model %s: billing_mode = %q, want %q", m.Name, m.BillingMode, want[m.Name])
		}
	}
}
