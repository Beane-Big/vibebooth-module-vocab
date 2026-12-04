package main

import (
	"net/http"
	"strconv"
)

// registerExt 注册仅供平台内网其他模块调用的只读词库接口（网关排除 /api/vocab/ext/）。
func registerExt(mux *http.ServeMux, deck *Deck) {
	mux.HandleFunc("GET /api/vocab/ext/v1/deck", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id":    deck.ID,
			"name":  deck.Name,
			"total": len(deck.Words),
		})
	})
	mux.HandleFunc("GET /api/vocab/ext/v1/words", func(w http.ResponseWriter, r *http.Request) {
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
