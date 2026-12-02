package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func makeTestZhPack(t *testing.T, entries map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zh-audio.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE audio (hash TEXT PRIMARY KEY, text TEXT NOT NULL, mp3 BLOB NOT NULL, duration_ms INTEGER NOT NULL)`,
		`INSERT INTO meta(key, value) VALUES ('schema', '1'), ('speaker', 'Serena'), ('model', 'Qwen/Qwen3-TTS-12Hz-1.7B-CustomVoice')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for text, mp3 := range entries {
		sum := sha256.Sum256([]byte(text))
		h := hex.EncodeToString(sum[:])
		if _, err := db.Exec(`INSERT INTO audio(hash, text, mp3, duration_ms) VALUES (?, ?, ?, ?)`, h, text, mp3, 1200); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestZhPackMissingReturnsNil(t *testing.T) {
	pack, err := openZhPack(filepath.Join(t.TempDir(), "does-not-exist.db"))
	if err != nil || pack != nil {
		t.Fatalf("missing pack should return (nil, nil), got (%v, %v)", pack, err)
	}
}

func TestZhPackServesWithoutTTSContainer(t *testing.T) {
	deck, err := LoadDeck(coreDeck)
	if err != nil {
		t.Fatal(err)
	}
	dict, err := LoadDict(dictData)
	if err != nil {
		t.Fatal(err)
	}

	defText := plainZhAll(deck.Words[0].Zh)
	sentText := deck.Words[0].Ex[0].Zh
	missText := deck.Words[1].Ex[0].Zh

	packPath := makeTestZhPack(t, map[string][]byte{
		defText:  []byte("packed-mp3-def"),
		sentText: []byte("packed-mp3-sent"),
	})
	pack, err := openZhPack(packPath)
	if err != nil {
		t.Fatal(err)
	}
	defer pack.Close()

	if pack.count != 2 || pack.meta["speaker"] != "Serena" {
		t.Fatalf("unexpected pack metadata: count=%d meta=%v", pack.count, pack.meta)
	}

	srv, calls := fakeTTS(t)
	cacheDir := t.TempDir()
	sp := newSpeaker(srv.URL, cacheDir, deck, dict)
	sp.zhPack = pack
	mux := http.NewServeMux()
	sp.register(mux)

	// 1. 命中音频包的中文直接返回，不调用语音容器，也不写 /data/tts 磁盘缓存。
	if rec := getTTS(mux, "zf_001", defText); rec.Code != 200 || rec.Body.String() != "packed-mp3-def" {
		t.Fatalf("def lookup failed: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := getTTS(mux, "zf_001", sentText); rec.Code != 200 || rec.Body.String() != "packed-mp3-sent" {
		t.Fatalf("sent lookup failed: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 calls to TTS container for packed Chinese audio, got %d", calls.Load())
	}
	if ents, _ := os.ReadDir(cacheDir); len(ents) != 0 {
		t.Fatalf("expected packed Chinese audio not to duplicate into cache dir, found %d entries", len(ents))
	}

	// 2. 即使语音容器彻底离线，已打包的中文依然正常返回 200。
	srv.Close()
	if rec := getTTS(mux, "zf_001", defText); rec.Code != 200 || rec.Body.String() != "packed-mp3-def" {
		t.Fatalf("packed audio should work when TTS container is down: code=%d", rec.Code)
	}

	// 3. 音频包里没有且语音容器离线时返回 503（前端自动降级浏览器朗读）。
	if rec := getTTS(mux, "zf_001", missText); rec.Code != 503 {
		t.Fatalf("missing packed audio with TTS down should return 503, got %d", rec.Code)
	}

	// 4. 英文声音不查中文包，仍走语音容器。
	srv2, calls2 := fakeTTS(t)
	sp2 := newSpeaker(srv2.URL, t.TempDir(), deck, dict)
	sp2.zhPack = pack
	mux2 := http.NewServeMux()
	sp2.register(mux2)
	if rec := getTTS(mux2, "af_heart", deck.Words[0].W); rec.Code != 200 || calls2.Load() != 1 {
		t.Fatalf("English should still use TTS container: code=%d calls=%d", rec.Code, calls2.Load())
	}

	// 5. 校验 Go 白名单条数与离线打包脚本 scripts/build-zh-audio.py 提取条数完全一致。
	if len(sp.zh) != 12494 {
		t.Fatalf("expected 12494 unique Chinese texts in speaker allowlist, got %d", len(sp.zh))
	}
}
