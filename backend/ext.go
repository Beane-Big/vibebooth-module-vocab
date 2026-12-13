package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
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

type legacyVideoDefaults struct {
	Count       int    `json:"count"`
	Name        string `json:"name"`
	AppendRange bool   `json:"appendRange"`
}

type legacyVideoChapter struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Title string  `json:"title"`
}

type legacyVideoJob struct {
	ID        int64                `json:"id"`
	State     string               `json:"state"`
	Done      int                  `json:"done"`
	Total     int                  `json:"total"`
	From      int                  `json:"from"`
	Count     int                  `json:"count"`
	Name      string               `json:"name,omitempty"`
	Chapters  []legacyVideoChapter `json:"chapters,omitempty"`
	CreatedAt time.Time            `json:"createdAt"`
	ExpiresAt *time.Time           `json:"expiresAt,omitempty"`
	Retry     bool                 `json:"retry"`
	HasFile   bool                 `json:"hasFile,omitempty"`
}

type legacySavedVideoJob struct {
	Job   legacyVideoJob `json:"job"`
	Words []*Word        `json:"words"`
}

type legacyVideoAsset struct {
	Kind      string    `json:"kind"`
	Duration  float64   `json:"duration"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type legacyVideoSnapshot struct {
	HasData   bool                        `json:"hasData"`
	Next      int                         `json:"next"`
	Completed bool                        `json:"completed"`
	Defaults  legacyVideoDefaults         `json:"defaults"`
	Jobs      []legacySavedVideoJob       `json:"jobs"`
	Assets    map[string]legacyVideoAsset `json:"assets"`
}

func sqliteTableExists(db *sql.DB, name string) bool {
	var exists int
	return db != nil && db.QueryRow("SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&exists) == nil && exists > 0
}

func validLegacyAssetKind(kind string) bool {
	return kind == "intro" || kind == "outro" || kind == "cover"
}

// registerLegacyVideoExt 暴露拆分前 vocab 卷中遗留的视频制作历史与片头片尾素材（只读，仅供内网 vidcraft 一次性迁移到 admin 账号）。
func registerLegacyVideoExt(mux *http.ServeMux, db *sql.DB, videosDir string) {
	mux.HandleFunc("GET /api/vocab/ext/v1/legacy-video", func(w http.ResponseWriter, _ *http.Request) {
		snap := legacyVideoSnapshot{
			Next:     1,
			Defaults: legacyVideoDefaults{Count: 20},
			Jobs:     []legacySavedVideoJob{},
			Assets:   map[string]legacyVideoAsset{},
		}
		if sqliteTableExists(db, "video_exports") {
			var raw string
			if err := db.QueryRow("SELECT data FROM video_exports WHERE id=1").Scan(&raw); err == nil {
				var saved struct {
					Next      int
					Completed bool
					Defaults  legacyVideoDefaults
					Jobs      []legacySavedVideoJob
				}
				if err := json.Unmarshal([]byte(raw), &saved); err == nil {
					if saved.Next > 0 {
						snap.Next = saved.Next
					}
					snap.Completed = saved.Completed
					if saved.Defaults.Count > 0 || saved.Defaults.Name != "" || saved.Defaults.AppendRange {
						snap.Defaults = saved.Defaults
					}
					for _, rec := range saved.Jobs {
						if rec.Job.ID > 0 {
							if _, err := os.Stat(filepath.Join(videosDir, strconv.FormatInt(rec.Job.ID, 10), "video.mp4")); err == nil {
								rec.Job.HasFile = true
							}
						}
						snap.Jobs = append(snap.Jobs, rec)
					}
				}
			}
		}
		if sqliteTableExists(db, "video_assets") {
			if rows, err := db.Query("SELECT kind,file,duration,size,updated_at FROM video_assets"); err == nil {
				defer rows.Close()
				for rows.Next() {
					var kind, file, stamp string
					var duration float64
					var size int64
					if err := rows.Scan(&kind, &file, &duration, &size, &stamp); err != nil {
						continue
					}
					if !validLegacyAssetKind(kind) || filepath.Base(file) != file {
						continue
					}
					if _, err := os.Stat(filepath.Join(videosDir, "assets", file)); err != nil {
						continue
					}
					ts, err := time.Parse(time.RFC3339Nano, stamp)
					if err != nil {
						ts = time.Now().UTC()
					}
					snap.Assets[kind] = legacyVideoAsset{
						Kind:      kind,
						Duration:  duration,
						Size:      size,
						UpdatedAt: ts,
					}
				}
			}
		}
		snap.HasData = snap.Next > 1 || snap.Completed || snap.Defaults.Name != "" || snap.Defaults.AppendRange || len(snap.Jobs) > 0 || len(snap.Assets) > 0
		writeJSON(w, http.StatusOK, snap)
	})

	mux.HandleFunc("GET /api/vocab/ext/v1/legacy-video/asset/{kind}", func(w http.ResponseWriter, r *http.Request) {
		kind := r.PathValue("kind")
		if !validLegacyAssetKind(kind) || !sqliteTableExists(db, "video_assets") {
			writeError(w, http.StatusNotFound, "没有这类素材")
			return
		}
		var file string
		if err := db.QueryRow("SELECT file FROM video_assets WHERE kind=?", kind).Scan(&file); err != nil || filepath.Base(file) != file {
			writeError(w, http.StatusNotFound, "尚未上传素材")
			return
		}
		f, err := os.Open(filepath.Join(videosDir, "assets", file))
		if err != nil {
			writeError(w, http.StatusNotFound, "尚未上传素材")
			return
		}
		defer f.Close()
		if kind == "cover" {
			w.Header().Set("Content-Type", "image/jpeg")
			http.ServeContent(w, r, "cover.jpg", time.Time{}, f)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, kind+".mp4", time.Time{}, f)
	})

	mux.HandleFunc("GET /api/vocab/ext/v1/legacy-video/file/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "无效的视频编号")
			return
		}
		f, err := os.Open(filepath.Join(videosDir, strconv.FormatInt(id, 10), "video.mp4"))
		if err != nil {
			writeError(w, http.StatusNotFound, "视频文件不存在")
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "video.mp4", time.Time{}, f)
	})
}
