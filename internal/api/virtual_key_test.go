package api

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cloudomni/omnigate/internal/store"
	"github.com/go-chi/chi/v5"
)

func setupTestDB(t *testing.T) *store.Store {
	t.Helper()
	f, err := os.CreateTemp("", "omnigate-api-test-*.db")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := store.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func withURLParam(r *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func TestVirtualKeyCreate(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)
	db.DB.Create(&store.Route{Name: "route1"})
	db.DB.Create(&store.Route{Name: "route2"})

	req := CreateVirtualKeyRequest{
		Name:          "test-key",
		RPMLimit:      100,
		TotalBudget:   50.0,
		AllowedRoutes: []string{"route1", "route2"},
	}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/virtual-keys", bytes.NewReader(body))

	handler.Create(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp VirtualKeyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}

	if resp.Name != "test-key" {
		t.Errorf("name mismatch: %s", resp.Name)
	}
	if resp.KeyValue[:3] != "vk-" {
		t.Errorf("key_value should start with vk-: %s", resp.KeyValue)
	}
	if len(resp.KeyValue) < 20 {
		t.Error("key_value should be full length on create")
	}
	if resp.RPMLimit != 100 {
		t.Errorf("rpm_limit mismatch: %d", resp.RPMLimit)
	}
	if len(resp.AllowedRoutes) != 2 {
		t.Errorf("allowed_routes mismatch: %v", resp.AllowedRoutes)
	}
}

func TestVKAllowedRoutesNameResolution(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	// 未知名 → 400
	body, _ := json.Marshal(CreateVirtualKeyRequest{Name: "vk1", AllowedRoutes: []string{"ghost"}})
	w := httptest.NewRecorder()
	handler.Create(w, httptest.NewRequest("POST", "/api/virtual-keys", bytes.NewReader(body)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown route: %d — %s", w.Code, w.Body.String())
	}

	// 已知名 → DB 存 ID，响应回名称
	db.DB.Create(&store.Route{Name: "alpha"})
	db.DB.Create(&store.Route{Name: "beta"})
	body, _ = json.Marshal(CreateVirtualKeyRequest{Name: "vk2", AllowedRoutes: []string{"alpha", "beta"}})
	w = httptest.NewRecorder()
	handler.Create(w, httptest.NewRequest("POST", "/api/virtual-keys", bytes.NewReader(body)))
	if w.Code != 200 {
		t.Fatalf("create: %d — %s", w.Code, w.Body.String())
	}
	var resp VirtualKeyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.AllowedRoutes) != 2 || resp.AllowedRoutes[0] != "alpha" || resp.AllowedRoutes[1] != "beta" {
		t.Fatalf("response allowed_routes = %v", resp.AllowedRoutes)
	}
	vk, err := db.GetVirtualKey(resp.ID)
	if err != nil {
		t.Fatalf("load vk: %v", err)
	}
	if vk.AllowedRoutes != "[1,2]" {
		t.Fatalf("db allowed_routes = %s, want [1,2]", vk.AllowedRoutes)
	}

	// 更新为空数组 = 全部允许
	empty := []string{}
	ub, _ := json.Marshal(UpdateVirtualKeyRequest{AllowedRoutes: &empty})
	req := httptest.NewRequest("PUT", "/api/virtual-keys/1", bytes.NewReader(ub))
	w = httptest.NewRecorder()
	handler.Update(w, withURLParam(req, "id", "1"))
	if w.Code != 200 {
		t.Fatalf("update: %d — %s", w.Code, w.Body.String())
	}
	vk2, err := db.GetVirtualKey(resp.ID)
	if err != nil {
		t.Fatalf("reload vk: %v", err)
	}
	if vk2.AllowedRoutes != "[]" {
		t.Fatalf("db allowed_routes after update = %s, want []", vk2.AllowedRoutes)
	}
}

func TestVirtualKeyCreateMissingName(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	req := CreateVirtualKeyRequest{RPMLimit: 100}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/virtual-keys", bytes.NewReader(body))

	handler.Create(w, r)

	if w.Code != 400 {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestVirtualKeyList(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	// Create some keys
	for i := 0; i < 3; i++ {
		vk := &store.VirtualKey{Name: "test", Status: "active"}
		db.CreateVirtualKey(vk)
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/virtual-keys", nil)

	handler.List(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var resp []VirtualKeyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if len(resp) != 3 {
		t.Errorf("expected 3 keys, got %d", len(resp))
	}

	// Check keys are masked
	for _, vk := range resp {
		if len(vk.KeyValue) > 20 {
			t.Error("key_value should be masked in list")
		}
	}
}

func TestVirtualKeyGet(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	vk := &store.VirtualKey{Name: "test", Status: "active"}
	db.CreateVirtualKey(vk)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/virtual-keys/1", nil)
	r = withURLParam(r, "id", "1")

	handler.Get(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var resp VirtualKeyResponse
	json.Unmarshal(w.Body.Bytes(), &resp)

	if resp.Name != "test" {
		t.Errorf("name mismatch: %s", resp.Name)
	}
}

func TestVirtualKeyUpdate(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	vk := &store.VirtualKey{
		Name:           "test",
		Status:         "active",
		RPMLimit:       100,
		TotalBudgetUSD: 50.0,
	}
	db.CreateVirtualKey(vk)

	newName := "updated"
	newStatus := "disabled"
	newRPM := int64(200)
	req := UpdateVirtualKeyRequest{
		Name:     &newName,
		Status:   &newStatus,
		RPMLimit: &newRPM,
	}
	body, _ := json.Marshal(req)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/api/virtual-keys/1", bytes.NewReader(body))
	r = withURLParam(r, "id", "1")

	handler.Update(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	// Verify update
	vk2, _ := db.GetVirtualKey(1)
	if vk2.Name != "updated" {
		t.Errorf("name not updated: %s", vk2.Name)
	}
	if vk2.Status != "disabled" {
		t.Errorf("status not updated: %s", vk2.Status)
	}
	if vk2.RPMLimit != 200 {
		t.Errorf("rpm_limit not updated: %d", vk2.RPMLimit)
	}
}

func TestVirtualKeyDelete(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	vk := &store.VirtualKey{Name: "test", Status: "active"}
	db.CreateVirtualKey(vk)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("DELETE", "/api/virtual-keys/1", nil)
	r = withURLParam(r, "id", "1")

	handler.Delete(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	// Verify deleted
	_, err := db.GetVirtualKey(1)
	if err == nil {
		t.Error("key should be deleted")
	}
}

func TestVirtualKeyResetBudget(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	vk := &store.VirtualKey{
		Name:           "test",
		Status:         "active",
		TotalBudgetUSD: 100.0,
		UsedUSD:        80.0,
	}
	db.CreateVirtualKey(vk)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/virtual-keys/1/reset-budget", nil)
	r = withURLParam(r, "id", "1")

	handler.ResetBudget(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	// Verify reset
	vk2, _ := db.GetVirtualKey(1)
	if vk2.UsedUSD != 0 {
		t.Errorf("used should be 0, got %f", vk2.UsedUSD)
	}
}

func TestVirtualKeyRevealKey(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	vk := &store.VirtualKey{Name: "test", Status: "active"}
	db.CreateVirtualKey(vk)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/virtual-keys/1/reveal-key", nil)
	r = withURLParam(r, "id", "1")

	handler.RevealKey(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var resp map[string]string
	json.Unmarshal(w.Body.Bytes(), &resp)

	if resp["key_value"] != vk.KeyValue {
		t.Error("full key_value should be revealed")
	}
}

// TestVKShortKeyNeverReturnedInFull 锁定脱敏对短密钥同样生效：截断式脱敏在
// len(key_value) <= 12 时会原样返回原文（门户 /me 正是传 includeFullKey=false），
// 等于把密钥明文交给任何拿到该密钥的人。
func TestVKShortKeyNeverReturnedInFull(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)
	vk := &store.VirtualKey{Name: "short", Status: "active", KeyValue: "vk-abcd"}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}

	got := handler.toVKResponse(vk, false)
	if got.KeyValue == vk.KeyValue {
		t.Fatalf("短密钥被原样返回：%q", got.KeyValue)
	}
	if got.KeyValue != "*******" {
		t.Errorf("masked = %q, want %q", got.KeyValue, "*******")
	}

	// 创建时仍须给出完整值（否则用户拿不到密钥）
	if full := handler.toVKResponse(vk, true); full.KeyValue != vk.KeyValue {
		t.Errorf("includeFullKey=true 应返回原文，got %q", full.KeyValue)
	}
}

// TestVKAllowedRoutesInvalidFlag 锁「白名单损坏」与「不限路由」在响应里可区分：
// 前者在 /v1 上会被全部拒绝，显示成不限路由是反的。
func TestVKAllowedRoutesInvalidFlag(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	broken := &store.VirtualKey{Name: "broken", Status: "active", AllowedRoutes: "{not-json"}
	if err := db.CreateVirtualKey(broken); err != nil {
		t.Fatal(err)
	}
	resp := handler.toVKResponse(broken, false)
	if !resp.AllowedRoutesInvalid {
		t.Error("损坏的 allowed_routes 应置 allowed_routes_invalid")
	}
	if len(resp.AllowedRoutes) != 0 {
		t.Errorf("损坏的白名单不应解析出路由：%v", resp.AllowedRoutes)
	}

	// 正常密钥不受影响：不限路由与受限路由都不该被标记为损坏
	open := &store.VirtualKey{Name: "open", Status: "active", AllowedRoutes: "[]"}
	if err := db.CreateVirtualKey(open); err != nil {
		t.Fatal(err)
	}
	if got := handler.toVKResponse(open, false); got.AllowedRoutesInvalid {
		t.Error("[] 表示不限路由，不应标记为损坏")
	}
}

// TestVirtualKeyRejectsNegativeBudget 负额度必须拒绝：硬限用 used >= total，
// 负数会让该密钥的每个请求都 402，而告警侧按 total<=0 当成不限额永远不提醒。
func TestVirtualKeyRejectsNegativeBudget(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	handler := NewVirtualKeyHandler(db, nil)

	body, _ := json.Marshal(CreateVirtualKeyRequest{Name: "neg", TotalBudget: -5})
	w := httptest.NewRecorder()
	handler.Create(w, httptest.NewRequest("POST", "/api/virtual-keys", bytes.NewReader(body)))
	if w.Code != 400 {
		t.Errorf("创建负额度: got %d, want 400 (%s)", w.Code, w.Body.String())
	}

	vk := &store.VirtualKey{Name: "ok", Status: "active"}
	if err := db.CreateVirtualKey(vk); err != nil {
		t.Fatal(err)
	}
	neg := -1.0
	body, _ = json.Marshal(UpdateVirtualKeyRequest{TotalBudget: &neg})
	w = httptest.NewRecorder()
	r := withURLParam(httptest.NewRequest("PUT", "/api/virtual-keys/1", bytes.NewReader(body)), "id", "1")
	handler.Update(w, r)
	if w.Code != 400 {
		t.Errorf("更新为负额度: got %d, want 400 (%s)", w.Code, w.Body.String())
	}

	// 0 = 不限额，必须放行
	zero := 0.0
	body, _ = json.Marshal(UpdateVirtualKeyRequest{TotalBudget: &zero})
	w = httptest.NewRecorder()
	r = withURLParam(httptest.NewRequest("PUT", "/api/virtual-keys/1", bytes.NewReader(body)), "id", "1")
	handler.Update(w, r)
	if w.Code != 200 {
		t.Errorf("0 表示不限额: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
}

// TestValidateTotalBudgetRejectsNonFinite 非有限值写进库后所有比较行为都不确定，直接拒绝。
func TestValidateTotalBudgetRejectsNonFinite(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.01} {
		if err := validateTotalBudget(v); err == nil {
			t.Errorf("validateTotalBudget(%v) = nil, want error", v)
		}
	}
	for _, v := range []float64{0, 0.01, 100} {
		if err := validateTotalBudget(v); err != nil {
			t.Errorf("validateTotalBudget(%v) = %v, want nil", v, err)
		}
	}
}
