package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSpeakerProxyAndWhitelist(t *testing.T) {
	deck := &Deck{
		ID:   "test",
		Name: "测试词库",
		Words: []Word{{
			N: 1, F: 1, W: "apple", Zh: []string{"n. 苹果"},
			Ex: []Example{{En: "Eat an apple.", Zh: "吃个苹果。"}},
		}},
	}
	var gotPrefetch string
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tts/ext/v1/synthesize" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotPrefetch = r.Header.Get("X-TTS-Prefetch")
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		etag := `"` + in["voice"] + ":" + in["text"] + `"`
		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write([]byte("mp3:" + in["voice"] + ":" + in["text"]))
	}))
	defer ttsSrv.Close()

	sp := newSpeaker(ttsSrv.URL, deck, Dict{})
	api := http.NewServeMux()
	sp.register(api)

	// Allowed word with prefetch header
	req := httptest.NewRequest(http.MethodGet, "/api/vocab/tts?voice=af_heart&text=Apple", nil)
	req.Header.Set("X-Vocab-Prefetch", "1")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "mp3:af_heart:apple" {
		t.Fatalf("unexpected response: %d %q", rec.Code, rec.Body.String())
	}
	if gotPrefetch != "1" {
		t.Fatalf("expected X-TTS-Prefetch=1, got %q", gotPrefetch)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected Cache-Control private, no-cache, got %q", cc)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header from tts proxy")
	}

	// Conditional request with matching ETag returns 304
	req = httptest.NewRequest(http.MethodGet, "/api/vocab/tts?voice=af_heart&text=Apple", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified, got %d %q", rec.Code, rec.Body.String())
	}

	// Disallowed arbitrary text returns 400
	req = httptest.NewRequest(http.MethodGet, "/api/vocab/tts?voice=af_heart&text=unauthorized_phrase", nil)
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-whitelist text, got %d", rec.Code)
	}

	// Unavailable TTS service returns 503
	downSp := newSpeaker("http://127.0.0.1:1", deck, Dict{})
	downAPI := http.NewServeMux()
	downSp.register(downAPI)
	req = httptest.NewRequest(http.MethodGet, "/api/vocab/tts?voice=af_heart&text=apple", nil)
	rec = httptest.NewRecorder()
	downAPI.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when tts down, got %d", rec.Code)
	}
}

func TestExtDeckAPI(t *testing.T) {
	deck, err := LoadDeck(coreDeck)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerExt(mux, deck)

	req := httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/deck", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("deck failed: %d", rec.Code)
	}
	var info struct {
		ID    string `json:"id"`
		Total int    `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.Total != len(deck.Words) {
		t.Fatalf("unexpected deck info: %v %+v", err, info)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/vocab/ext/v1/words?from=1&count=3", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("words failed: %d", rec.Code)
	}
	var words []Word
	if err := json.Unmarshal(rec.Body.Bytes(), &words); err != nil || len(words) != 3 {
		t.Fatalf("unexpected words: %v len=%d", err, len(words))
	}
}

func TestSpeakerAutoUpgradesToDrama3AndFallbacks(t *testing.T) {
	deck := &Deck{
		ID:   "test",
		Name: "测试词库",
		Words: []Word{{
			N: 1, F: 1, W: "apple", Zh: []string{"n. 苹果"},
			Ex: []Example{{En: "Eat an apple.", Zh: "吃个苹果。"}},
		}},
	}
	dramaHealthy := true
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tts/ext/v1/voices" {
			writeJSON(w, http.StatusOK, []map[string]string{
				{"id": "drama_en_default"},
				{"id": "drama_zh_default"},
				{"id": "af_heart"},
				{"id": "zf_001"},
			})
			return
		}
		if r.URL.Path != "/api/tts/ext/v1/synthesize" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if in["voice"] == "drama_en_default" && !dramaHealthy {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write([]byte("mp3:" + in["voice"] + ":" + in["text"]))
	}))
	defer ttsSrv.Close()

	sp := newSpeaker(ttsSrv.URL, deck, Dict{})
	api := http.NewServeMux()
	sp.register(api)

	req := httptest.NewRequest(http.MethodGet, "/api/vocab/tts?voice=af_heart&text=apple", nil)
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "mp3:drama_en_default:Apple." {
		t.Fatalf("expected drama3 upgrade, got %d %q", rec.Code, rec.Body.String())
	}

	dramaHealthy = false
	req = httptest.NewRequest(http.MethodGet, "/api/vocab/tts?voice=af_heart&text=apple", nil)
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "mp3:af_heart:apple" {
		t.Fatalf("expected kokoro fallback, got %d %q", rec.Code, rec.Body.String())
	}
}
