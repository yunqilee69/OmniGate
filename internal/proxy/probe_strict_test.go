package proxy

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudomni/omnigate/internal/config"
	"github.com/cloudomni/omnigate/internal/store"
)

func TestStrictProbeOK(t *testing.T) {
	tests := []struct {
		name      string
		modelType string
		body      string
		want      bool
	}{
		{"chat choices", "chat", `{"choices":[{"message":{"content":"pong"}}]}`, true},
		{"chat usage only", "chat", `{"usage":{"prompt_tokens":1}}`, true},
		{"chat html", "chat", `<html>maintenance</html>`, false},
		{"chat error json", "chat", `{"error":{"message":"bad"}}`, false},
		{"messages content", "chat", `{"content":[{"type":"text","text":"pong"}]}`, true},
		{"responses output", "chat", `{"output":[{"type":"message"}]}`, true},
		{"gemini candidates", "chat", `{"candidates":[{"content":{}}]}`, true},
		{"embedding data", "embedding", `{"data":[{"embedding":[0.1]}]}`, true},
		{"embedding empty", "embedding", `{"data":[]}`, false},
		{"rerank results", "rerank", `{"results":[{"index":0}]}`, true},
		{"image data", "image", `{"data":[{"url":"x"}]}`, true},
		{"empty object", "chat", `{}`, false},
		{"non-json", "chat", `pong`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := strictProbeOK(tt.modelType, []byte(tt.body))
			if got != tt.want {
				t.Fatalf("strictProbeOK(%q, %q) = %v (%s), want %v", tt.modelType, tt.body, got, reason, tt.want)
			}
		})
	}
}

func TestProbeModelKeyRejectsInvalidBinding(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "probe-key.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rt, err := config.NewRuntimeManager(st)
	if err != nil {
		t.Fatal(err)
	}

	p := store.Provider{Name: "p1", BaseURL: "https://example.test"}
	st.DB.Create(&p)
	p2 := store.Provider{Name: "p2", BaseURL: "https://example2.test"}
	st.DB.Create(&p2)
	m := store.Model{ProviderID: p.ID, Name: "m1", Type: "chat"}
	st.DB.Create(&m)
	bound := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-bound"}
	st.DB.Create(&bound)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: bound.ID})
	unbound := store.ApiKey{ProviderID: p.ID, KeyValue: "sk-unbound"}
	st.DB.Create(&unbound)
	cross := store.ApiKey{ProviderID: p2.ID, KeyValue: "sk-cross"}
	st.DB.Create(&cross)
	st.DB.Create(&store.ModelKey{ModelID: m.ID, KeyID: cross.ID})

	if res := ProbeModelKey(context.Background(), st, rt, m.ID, unbound.ID, ProbeOptions{}); res.ErrCode != "no_key_bound" {
		t.Fatalf("unbound key should be rejected, got %+v", res)
	}
	if res := ProbeModelKey(context.Background(), st, rt, m.ID, cross.ID, ProbeOptions{}); res.ErrCode != "key_provider_mismatch" {
		t.Fatalf("cross-provider key should be rejected, got %+v", res)
	}
}
