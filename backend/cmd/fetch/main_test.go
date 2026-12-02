package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFetchResumeAndVerify(t *testing.T) {
	payload := []byte(strings.Repeat("vocab-zh-audio-pack-test-data-", 4096))
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	var sawRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		sawRange = rng
		if strings.HasPrefix(rng, "bytes=") {
			start, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"))
			if start >= len(payload) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)-start))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start:])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	partPath := filepath.Join(dir, "zh-audio.db.part")
	outPath := filepath.Join(dir, "zh-audio.db")

	// 预先写入前一半字节，模拟上次超时中断后留在 BuildKit 缓存里的半截文件。
	half := len(payload) / 2
	if err := os.WriteFile(partPath, payload[:half], 0o644); err != nil {
		t.Fatal(err)
	}

	if err := downloadResume(srv.URL, partPath, 1); err != nil {
		t.Fatal(err)
	}
	if sawRange != fmt.Sprintf("bytes=%d-", half) {
		t.Fatalf("expected Range bytes=%d-, got %q", half, sawRange)
	}
	ok, got := verifySHA256(partPath, wantSHA)
	if !ok {
		t.Fatalf("sha256 mismatch: got %s, want %s", got, wantSHA)
	}
	if err := copyAtomic(partPath, outPath); err != nil {
		t.Fatal(err)
	}
	finalBytes, err := os.ReadFile(outPath)
	if err != nil || len(finalBytes) != len(payload) {
		t.Fatalf("unexpected output file size %d, err=%v", len(finalBytes), err)
	}
}
