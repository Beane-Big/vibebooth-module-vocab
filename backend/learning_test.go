package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Beane-Big/vibebooth/packages/sdk-go/auth"
)

func TestSwitchLearningDeckPreservesExistingPlan(t *testing.T) {
	ctx := context.Background()
	store, core, _ := newTestStore(t)
	dict, err := LoadDict(dictData)
	if err != nil {
		t.Fatal(err)
	}
	coreTotal := len(core.Words)
	all, decks, err := loadLearning(core, dict)
	if err != nil {
		t.Fatal(err)
	}
	if len(decks) != 10 || len(core.Words) != coreTotal {
		t.Fatalf("词库或核心词库数量错误：%d / %d", len(decks), len(core.Words))
	}
	for i, word := range core.Words {
		if word.N != i+1 || len(word.Ex) < 2 {
			t.Fatalf("视频核心词库第 %d 个位置无法导出", i+1)
		}
	}
	if !decks["primary"].Has("apple") {
		t.Fatal("小学词库缺少基础词")
	}
	if core.Has("war") || all.Has("war") {
		t.Fatal("审核后的词库仍包含应排除的词")
	}
	for _, w := range decks["primary"].Words {
		if !decks["compulsory"].Has(w.W) {
			t.Fatalf("义务教育词库缺少小学词 %q", w.W)
		}
	}
	if _, err := store.db.Exec(`INSERT INTO settings (user_id, data) VALUES ('local', '{"startN":42,"planWords":7}')`); err != nil {
		t.Fatal(err)
	}
	plan, err := store.CreatePlan(ctx, "local", core.Lookup([]string{"apple", "book"}), 2)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandlers(all, dict, store)
	h.decks = decks
	mux := http.NewServeMux()
	h.register(mux)
	handler := auth.Standalone("测试")(mux)
	call := func(method, path, body string, status int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/api/vocab/"+path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	call("PUT", "learning", `{"deck":"primary","planWords":5,"complete":true}`, http.StatusOK)
	st, err := store.Settings(ctx, "local")
	if err != nil || st.DeckID != "primary" || st.StartN != 0 || st.PlanWords != 5 || !st.Guided {
		t.Fatalf("切库设置错误：%+v %v", st, err)
	}
	var resumed struct{ Item Plan }
	if err := json.Unmarshal(call("POST", "plans", `{"keepCurrent":true}`, http.StatusCreated), &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.Item.ID != plan.ID || resumed.Item.DeckID != "core" {
		t.Fatalf("切库后替换了已有计划：%+v", resumed.Item)
	}
	if err := store.Record(ctx, "local", Answer{Word: "apple", Kind: "plan", RefID: plan.ID, Mode: "look", OK: true}, 0, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishPlan(ctx, "local", plan.ID); err != nil {
		t.Fatal(err)
	}
	var next struct{ Item Plan }
	if err := json.Unmarshal(call("POST", "plans", `{}`, http.StatusCreated), &next); err != nil {
		t.Fatal(err)
	}
	if next.Item.DeckID != "primary" || len(next.Item.Words) != 5 {
		t.Fatalf("新计划未采用切换后的词库和词数：%+v", next.Item)
	}
	for _, word := range next.Item.Words {
		if word == "apple" || !decks["primary"].Has(word) {
			t.Fatalf("新计划包含已学词或库外词 %q", word)
		}
	}
	call("PUT", "learning", `{"deck":"core"}`, http.StatusOK)
	st, err = store.Settings(ctx, "local")
	if err != nil || st.StartN != 42 {
		t.Fatalf("切回后丢失旧起始位置：%+v %v", st, err)
	}
	var questions []struct{ Options []string }
	if err := json.Unmarshal(call("GET", "placement", "", http.StatusOK), &questions); err != nil || len(questions) < 10 {
		t.Fatalf("题库不足：%d %v", len(questions), err)
	}
	for _, q := range questions {
		if len(q.Options) != 4 {
			t.Fatal("评测题选项不足")
		}
	}
}
