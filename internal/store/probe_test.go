package store

import (
	"testing"
)

func seedProbeFixture(t *testing.T) (*Store, Provider, Model, ApiKey) {
	t.Helper()
	st := setupTestDB(t)
	p := Provider{Name: "p1", BaseURL: "https://example.test"}
	if err := st.DB.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	m := Model{ProviderID: p.ID, Name: "m1", Type: "chat"}
	if err := st.DB.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	k := ApiKey{ProviderID: p.ID, KeyValue: "sk-1"}
	if err := st.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&ModelKey{ModelID: m.ID, KeyID: k.ID}).Error; err != nil {
		t.Fatal(err)
	}
	return st, p, m, k
}

func TestListProbeCandidatesFilters(t *testing.T) {
	st, p, m, k := seedProbeFixture(t)
	const now = int64(1700000000)

	// 另一个同提供商的模型/密钥，用于类型过滤。
	mEmbed := Model{ProviderID: p.ID, Name: "m-embed", Type: "embedding"}
	st.DB.Create(&mEmbed)
	k2 := ApiKey{ProviderID: p.ID, KeyValue: "sk-2"}
	st.DB.Create(&k2)
	st.DB.Create(&ModelKey{ModelID: mEmbed.ID, KeyID: k2.ID})
	st.DB.Create(&ModelKey{ModelID: m.ID, KeyID: k2.ID})

	// 跨提供商的绑定：路由不认，候选也不能认。
	p2 := Provider{Name: "p2", BaseURL: "https://example2.test"}
	st.DB.Create(&p2)
	kCross := ApiKey{ProviderID: p2.ID, KeyValue: "sk-cross"}
	st.DB.Create(&kCross)
	st.DB.Create(&ModelKey{ModelID: m.ID, KeyID: kCross.ID})

	// 手动禁用的组合：同一模型另一把 key，验证 origin 过滤。
	kManual := ApiKey{ProviderID: p.ID, KeyValue: "sk-manual"}
	st.DB.Create(&kManual)
	st.DB.Create(&ModelKey{ModelID: m.ID, KeyID: kManual.ID})

	bans := []ModelKeyBan{
		{ModelID: m.ID, KeyID: k.ID, Status: "perm_banned", Origin: BanOriginAuto, LastError: "500"},
		{ModelID: m.ID, KeyID: kCross.ID, Status: "perm_banned", Origin: BanOriginAuto, LastError: "500"},
		{ModelID: m.ID, KeyID: k2.ID, Status: "perm_banned", Origin: BanOriginAuto, LastError: "401"},
		{ModelID: mEmbed.ID, KeyID: k2.ID, Status: "perm_banned", Origin: BanOriginAuto, LastError: "500"},
		{ModelID: m.ID, KeyID: kManual.ID, Status: "perm_banned", Origin: BanOriginManual, LastError: "403"},
	}
	for i := range bans {
		st.DB.Create(&bans[i])
	}

	got, err := st.ListProbeCandidates(now, []string{"chat"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].KeyID != k.ID || got[0].ModelID != m.ID {
		t.Fatalf("chat/non-auth candidates = %+v, want only m1/k1", got)
	}

	got, err = st.ListProbeCandidates(now, []string{"chat", "embedding"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("auth+embedding candidates = %+v, want 3 (m1k1, m1k2, memdedk2)", got)
	}

	got, err = st.ListProbeCandidates(now, []string{"embedding"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ModelID != mEmbed.ID {
		t.Fatalf("embedding candidates = %+v, want only embedding model", got)
	}

	if got, _ := st.ListProbeCandidates(now, nil, true); len(got) != 0 {
		t.Fatalf("empty types should select nothing, got %+v", got)
	}
}

func TestProbeLease(t *testing.T) {
	st, _, m, k := seedProbeFixture(t)
	ban := ModelKeyBan{
		ModelID: m.ID, KeyID: k.ID, Status: "perm_banned",
		Origin: BanOriginAuto, LastError: "500",
	}
	if err := st.DB.Create(&ban).Error; err != nil {
		t.Fatal(err)
	}

	ok, err := st.ClaimProbeLease(ban.ID, 100, 160)
	if err != nil || !ok {
		t.Fatalf("first claim should win: ok=%v err=%v", ok, err)
	}
	ok, err = st.ClaimProbeLease(ban.ID, 100, 160)
	if err != nil || ok {
		t.Fatalf("second claim should lose: ok=%v err=%v", ok, err)
	}
	ok, err = st.ClaimProbeLease(ban.ID, 161, 220)
	if err != nil || !ok {
		t.Fatalf("expired lease should be reclaimable: ok=%v err=%v", ok, err)
	}
}

func TestUpdateProbeFailureKeepsBreakerState(t *testing.T) {
	st, _, m, k := seedProbeFixture(t)
	ban := ModelKeyBan{
		ModelID: m.ID, KeyID: k.ID, Status: "perm_banned",
		Origin: BanOriginAuto, LastError: "500", FailCount: 3,
		BanReason: "连续 3 次失败（最近错误: 500）", BannedUntil: 0,
	}
	if err := st.DB.Create(&ban).Error; err != nil {
		t.Fatal(err)
	}

	if err := st.UpdateProbeFailure(ban.ID, 200, "500: upstream down", 500); err != nil {
		t.Fatal(err)
	}
	var got ModelKeyBan
	if err := st.DB.First(&got, ban.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ProbeFailCount != 1 || got.LastProbeAt != 200 || got.NextProbeAt != 500 || got.LastProbeOK {
		t.Fatalf("probe state not recorded: %+v", got)
	}
	if got.Status != "perm_banned" || got.FailCount != 3 || got.LastError != "500" {
		t.Fatalf("probe failure must not touch breaker state: %+v", got)
	}
	if got.LastProbeError != "500: upstream down" {
		t.Fatalf("probe error = %q", got.LastProbeError)
	}
}

func TestMigrateBanOrigin(t *testing.T) {
	st := setupTestDB(t)
	p := Provider{Name: "p1", BaseURL: "https://example.test"}
	st.DB.Create(&p)
	m := Model{ProviderID: p.ID, Name: "m1", Type: "chat"}
	st.DB.Create(&m)

	manual := ModelKeyBan{ModelID: m.ID, KeyID: 1, Status: "perm_banned", BanReason: ManualBanReason, Origin: BanOriginAuto}
	auto := ModelKeyBan{ModelID: m.ID, KeyID: 2, Status: "perm_banned", BanReason: "连续 3 次失败（最近错误: 500）", Origin: BanOriginAuto}
	st.DB.Create(&manual)
	st.DB.Create(&auto)

	if err := st.migrateBanOrigin(); err != nil {
		t.Fatal(err)
	}
	var gotManual, gotAuto ModelKeyBan
	st.DB.Where("model_id = ? AND key_id = ?", m.ID, 1).First(&gotManual)
	st.DB.Where("model_id = ? AND key_id = ?", m.ID, 2).First(&gotAuto)
	if gotManual.Origin != BanOriginManual {
		t.Fatalf("manual ban origin = %q", gotManual.Origin)
	}
	if gotAuto.Origin != BanOriginAuto {
		t.Fatalf("auto ban origin = %q", gotAuto.Origin)
	}

	// 幂等：重复执行不改变结果。
	if err := st.migrateBanOrigin(); err != nil {
		t.Fatal(err)
	}
	st.DB.Where("model_id = ? AND key_id = ?", m.ID, 1).First(&gotManual)
	if gotManual.Origin != BanOriginManual {
		t.Fatalf("idempotent migrate changed origin to %q", gotManual.Origin)
	}
}
