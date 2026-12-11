package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

func deckRevision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

// registerExt 注册仅供平台内网其他模块调用的只读词库接口（网关排除 /api/vocab/ext/）。
func registerExt(mux *http.ServeMux, deck *Deck) {
	// 版本对应外部实际读到的词条，包括内容审核和原位替换。
	data, _ := json.Marshal(deck.Words)
	rev := deckRevision(data)
	mux.HandleFunc("GET /api/vocab/ext/v1/deck", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id":    deck.ID,
			"name":  deck.Name,
			"total": len(deck.Words),
			"rev":   rev,
		})
	})
	mux.HandleFunc("GET /api/vocab/ext/v1/words", func(w http.ResponseWriter, r *http.Request) {
		if raw := strings.TrimSpace(r.URL.Query().Get("words")); raw != "" {
			out := []*Word{}
			seen := map[string]bool{}
			for _, part := range strings.Split(raw, ",") {
				key := strings.TrimSpace(part)
				if key == "" || seen[key] {
					continue
				}
				seen[key] = true
				if word := deck.Get(key); word != nil {
					out = append(out, word)
					if len(out) >= 200 {
						break
					}
				}
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("from"))
		if from < 1 {
			from = 1
		}
		count, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if count < 1 {
			count = 20
		}
		writeJSON(w, http.StatusOK, deck.Range(from, min(200, count)))
	})
}
