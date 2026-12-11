package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Beane-Big/vibebooth/packages/sdk-go/auth"
)

func TestUpdateSettingsChangesOnlyUnseenPlanWords(t *testing.T) {
	ctx := context.Background()
	store, deck, _ := newTestStore(t)
	handler := newHandlers(deck, nil, store)
	st := defaultSettings()
	st.PlanWords = 4
	if _, err := store.SaveSettings(ctx, "user", st); err != nil {
		t.Fatal(err)
	}
	plan, err := store.CreatePlan(ctx, "user", deck.Range(101, 4), 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SavePlanPos(ctx, "user", plan.ID, 3, false); err != nil {
		t.Fatal(err)
	}
	st.PlanWords = 6
	if _, err := handler.saveStudySettings(ctx, "user", st); err != nil {
		t.Fatal(err)
	}
	extended, err := store.Plan(ctx, "user", plan.ID)
	if err != nil || len(extended.Words) != 6 || !slices.Equal(extended.Words[:4], plan.Words) ||
		extended.Words[4] != deck.Words[104].W || extended.Pos != 3 {
		t.Fatalf("扩充词数后计划进度或顺序错误：%+v, %v", extended, err)
	}
	st.StartN = 200
	saved, err := handler.saveStudySettings(ctx, "user", st)
	if err != nil || saved.StartN != 0 {
		t.Fatalf("应消耗本次学习使用的起始位置：%+v, %v", saved, err)
	}
	reordered, err := store.Plan(ctx, "user", plan.ID)
	if err != nil || len(reordered.Words) != 6 || !slices.Equal(reordered.Words[:2], plan.Words[:2]) ||
		reordered.Words[2] != deck.Words[199].W || reordered.Pos != 3 {
		t.Fatalf("修改起点后应保留已学部分：%+v, %v", reordered, err)
	}
	st = saved
	st.PlanWords = 1
	if _, err := handler.saveStudySettings(ctx, "user", st); err != nil {
		t.Fatal(err)
	}
	shortened, err := store.Plan(ctx, "user", plan.ID)
	if err != nil || !slices.Equal(shortened.Words, plan.Words[:2]) {
		t.Fatalf("缩减词数不应删除当前词和已学词：%+v, %v", shortened, err)
	}
}

func TestRemapExamplePositionAfterAddingExamples(t *testing.T) {
	deck := &Deck{Words: []Word{{W: "first", Ex: make([]Example, 5)}, {W: "second", Ex: make([]Example, 5)}}}
	deck.index()
	plan := &Plan{Words: []string{"first", "second"}, Examples: 5, Pos: 4}
	if got := remapExamplePosition(plan, deck, map[string]int{"first": 2, "second": 3}); got != 7 {
		t.Fatalf("加例句后应停在第二个词的同一例句，得到页码 %d", got)
	}
	plan.Words = []string{"removed", "first", "second"}
	plan.Pos = 7
	if got := remapExamplePosition(plan, deck, map[string]int{"removed": 2, "first": 2, "second": 3}); got != 7 {
		t.Fatalf("旧版下架词占用的页码应被扣除，得到页码 %d", got)
	}
}

func TestSwitchLearningDeckPreservesExistingPlan(t *testing.T) {
	ctx := context.Background()
	store, core, now := newTestStore(t)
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
	for _, word := range decks["core"].Words {
		if len(word.Ex) != 5 {
			t.Fatalf("核心学习词条 %q 应有五条例句", word.W)
		}
	}
	if !decks["primary"].Has("apple") {
		t.Fatal("小学词库缺少基础词")
	}
	// 重叠词使用同一组补充例句，视频核心词库则保留原有卡片。
	chore := all.Get("chore")
	if chore == nil || len(chore.Ex) < 2 {
		t.Fatal("公共词条 chore 缺少补充例句")
	}
	for _, id := range []string{"primary", "compulsory"} {
		if entry := decks[id].Get("chore"); entry == nil || !reflect.DeepEqual(entry.Ex, chore.Ex) {
			t.Fatalf("%s 未使用公共例句", id)
		}
	}
	if core.Has("war") || all.Has("war") {
		t.Fatal("审核后的词库仍包含应排除的词")
	}
	for _, key := range []string{"army", "assault"} {
		word := core.Get(key)
		if word == nil || len(word.Ex) != 5 || !all.Has(key) {
			t.Fatalf("恢复的核心词 %q 缺少五条例句", key)
		}
	}
	// 原来用过的替换词仍能从共享词条读取，历史计划不丢词。
	history := []string{"i", "army", "american", "assault"}
	lookup := (&handlers{deck: all, decks: decks}).withWords(&Plan{DeckID: "core"}, history, nil)
	if words := lookup["words"].([]*Word); len(words) != len(history) {
		t.Fatalf("历史计划解析了 %d/%d 个词", len(words), len(history))
	} else {
		for i, word := range words {
			if word.W != history[i] {
				t.Fatalf("历史计划第 %d 个词是 %q，预期 %q", i+1, word.W, history[i])
			}
		}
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
	if err := store.SavePlanPos(ctx, "local", plan.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(ctx, "local", Answer{Word: "apple", Kind: "plan", RefID: plan.ID, Mode: "look", OK: true}, 0, 3); err != nil {
		t.Fatal(err)
	}
	readHome := func() struct {
		Plan *Plan
		Deck deckInfo
	} {
		t.Helper()
		var home struct {
			Plan *Plan
			Deck deckInfo
		}
		if err := json.Unmarshal(call("GET", "home", "", http.StatusOK), &home); err != nil {
			t.Fatal(err)
		}
		return home
	}
	call("PUT", "learning", `{"deck":"primary","planWords":5,"complete":true}`, http.StatusOK)
	st, err := store.Settings(ctx, "local")
	if err != nil || st.DeckID != "primary" || st.StartN != 0 || st.PlanWords != 5 || !st.Guided {
		t.Fatalf("切库设置错误：%+v %v", st, err)
	}
	if home := readHome(); home.Plan != nil || home.Deck.Learned != 0 {
		t.Fatalf("小学词库不应继承核心词库计划或已学词：%+v", home)
	}
	apple := decks["primary"].Get("apple")
	var primary struct{ Item Plan }
	body := fmt.Sprintf(`{"from":%d,"keepCurrent":true}`, apple.N)
	if err := json.Unmarshal(call("POST", "plans", body, http.StatusCreated), &primary); err != nil {
		t.Fatal(err)
	}
	if primary.Item.DeckID != "primary" || len(primary.Item.Words) != 5 || primary.Item.Words[0] != "apple" {
		t.Fatalf("新词库应能重新学 apple：%+v", primary.Item)
	}
	if err := store.Record(ctx, "local", Answer{Word: "apple", Kind: "plan", RefID: primary.Item.ID, Mode: "look", OK: false}, 0, 3); err != nil {
		t.Fatal(err)
	}
	if err := store.SavePlanPos(ctx, "local", primary.Item.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(48 * time.Hour)
	if words, total, err := store.Due(ctx, "local", 0, 10, all.Has); err != nil || total != 1 || len(words) != 1 || words[0] != "apple" {
		t.Fatalf("全局到期复习只应有一个 apple：%v (%d) %v", words, total, err)
	}
	call("PUT", "learning", `{"deck":"core"}`, http.StatusOK)
	if home := readHome(); home.Plan == nil || home.Plan.ID != plan.ID || home.Plan.Pos != 1 || home.Deck.Learned != 1 {
		t.Fatalf("核心词库未恢复原计划和位置：%+v", home)
	}
	call("POST", "plans", `{"keepCurrent":true,"from":99999}`, http.StatusCreated)
	call("POST", "plans", `{"keepCurrent":true}`, http.StatusCreated)
	st, err = store.Settings(ctx, "local")
	if err != nil || st.StartN != 42 {
		t.Fatalf("切回后丢失旧起始位置：%+v %v", st, err)
	}
	call("PUT", "learning", `{"deck":"primary"}`, http.StatusOK)
	if home := readHome(); home.Plan == nil || home.Plan.ID != primary.Item.ID || home.Plan.LearnedAt == nil || home.Deck.Learned != 1 {
		t.Fatalf("小学词库未恢复待测试计划：%+v", home)
	}
	var options []deckInfo
	if err := json.Unmarshal(call("GET", "decks", "", http.StatusOK), &options); err != nil {
		t.Fatal(err)
	}
	for _, option := range options {
		want := 0
		if option.ID == "core" || option.ID == "primary" {
			want = 1
		}
		if option.Learned != want {
			t.Fatalf("%s 的已学数是 %d，应为 %d", option.ID, option.Learned, want)
		}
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
