package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtDeckAndWords(t *testing.T) {
	deck, err := LoadDeck(coreDeck)
	if err != nil {
		t.Fatal(err)
	}
	dict, err := LoadDict(dictData)
	if err != nil {
		t.Fatal(err)
	}
	all, _, err := loadLearning(deck, dict)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerExt(mux, deck)

	// /deck returns id, name, total, rev
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/deck", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("deck status = %d", rec.Code)
	}
	var info struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Total int    `json:"total"`
		Rev   string `json:"rev"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(deck.Words)
	if err != nil {
		t.Fatal(err)
	}
	if info.Total != len(deck.Words) || info.Rev != deckRevision(payload) {
		t.Fatalf("unexpected deck info: %+v", info)
	}

	// /words default count = 20, negative/zero clamped
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/words?from=-5&count=0", nil))
	var list []Word
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 20 || list[0].W != deck.Words[0].W {
		t.Fatalf("unexpected default words: len=%d", len(list))
	}

	// /words capped at 200
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/words?from=1&count=500", nil))
	list = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 200 {
		t.Fatalf("expected cap at 200, got %d", len(list))
	}

	// /words by explicit word list
	w0, w1 := deck.Words[0].W, deck.Words[1].W
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/words?words="+w1+","+w0+","+w1+",__missing__", nil))
	list = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].W != w1 || list[1].W != w0 {
		t.Fatalf("unexpected words lookup: %+v", list)
	}

	if !all.Has("chore") || deck.Has("chore") {
		t.Fatal("测试词 chore 应只存在于扩展词库")
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/words?words=army,chore", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].W != "army" || len(list[0].Ex) != 5 {
		t.Fatalf("内网接口应返回审核后的核心词卡：%+v", list)
	}
}
