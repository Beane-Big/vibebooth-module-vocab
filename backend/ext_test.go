package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestExtLegacyVideo(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "vocab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	videosDir := filepath.Join(dir, "videos")

	mux := http.NewServeMux()
	registerLegacyVideoExt(mux, store.db, videosDir)

	// No legacy tables -> hasData=false
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/legacy-video", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var snap legacyVideoSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.HasData {
		t.Fatalf("expected hasData=false on fresh db, got %+v", snap)
	}

	// Populate legacy video_exports & video_assets + files
	if _, err := store.db.Exec("CREATE TABLE video_exports (id INTEGER PRIMARY KEY CHECK(id=1), data TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("CREATE TABLE video_assets (kind TEXT PRIMARY KEY, file TEXT NOT NULL, duration REAL NOT NULL, size INTEGER NOT NULL, updated_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(videosDir, "3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(videosDir, "3", "video.mp4"), []byte("legacy-mp4"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(videosDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(videosDir, "assets", "clip-1.mp4"), []byte("legacy-intro"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	exp := now.Add(12 * time.Hour)
	rawState, _ := json.Marshal(map[string]any{
		"Next":      41,
		"Completed": false,
		"Defaults":  map[string]any{"count": 20, "name": "核心词汇", "appendRange": true},
		"Jobs": []map[string]any{
			{
				"job": map[string]any{
					"id": 3, "state": "ready", "done": 20, "total": 20,
					"from": 21, "count": 20, "name": "核心词汇 21-40",
					"createdAt": now, "expiresAt": exp,
				},
				"words": []*Word{{N: 21, W: "apple", Zh: []string{"n. 苹果"}}},
			},
		},
	})
	if _, err := store.db.Exec("INSERT INTO video_exports(id,data) VALUES(1,?)", string(rawState)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("INSERT INTO video_assets(kind,file,duration,size,updated_at) VALUES('intro','clip-1.mp4',2.5,12,?)", now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/legacy-video", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	snap = legacyVideoSnapshot{}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.HasData || snap.Next != 41 || len(snap.Jobs) != 1 || !snap.Jobs[0].Job.HasFile || snap.Assets["intro"].Duration != 2.5 {
		t.Fatalf("unexpected legacy snapshot: %+v", snap)
	}

	// Stream asset & video file
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/legacy-video/asset/intro", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "legacy-intro" {
		t.Fatalf("asset stream failed: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/legacy-video/file/3", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "legacy-mp4" {
		t.Fatalf("file stream failed: %d %q", rec.Code, rec.Body.String())
	}
}
