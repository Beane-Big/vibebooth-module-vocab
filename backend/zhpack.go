package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// zhPack 是离线预生成的中文音频只读 SQLite 包（由 scripts/build-zh-audio.py 生成）：
// 单文件存放全部词库释义与例句翻译的 MP3，后端直接按 sha256(text) 零延迟返回，
// 不经过语音容器，也不在数据卷里重复缓存。
type zhPack struct {
	db    *sql.DB
	path  string
	count int
	meta  map[string]string
}

func openZhPack(path string) (*zhPack, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("中文音频包路径是目录: %s", path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// immutable=1 + mode=ro：只读且不建 WAL/SHM 锁文件，放在容器只读文件系统里也能并发安全读取。
	slash := filepath.ToSlash(abs)
	if len(slash) > 0 && slash[0] != '/' {
		slash = "/" + slash
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     slash,
		RawQuery: "mode=ro&immutable=1",
	}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM audio").Scan(&count); err != nil {
		db.Close()
		return nil, fmt.Errorf("读取中文音频包失败: %w", err)
	}
	meta := map[string]string{}
	if rows, err := db.Query("SELECT key, value FROM meta"); err == nil {
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				meta[k] = v
			}
		}
	}
	return &zhPack{db: db, path: abs, count: count, meta: meta}, nil
}

func (p *zhPack) Lookup(ctx context.Context, text string) ([]byte, bool) {
	if p == nil || p.db == nil {
		return nil, false
	}
	sum := sha256.Sum256([]byte(text))
	hash := hex.EncodeToString(sum[:])
	var mp3 []byte
	if err := p.db.QueryRowContext(ctx, "SELECT mp3 FROM audio WHERE hash = ?", hash).Scan(&mp3); err != nil || len(mp3) == 0 {
		return nil, false
	}
	return mp3, true
}

func (p *zhPack) Close() error {
	if p == nil || p.db == nil {
		return nil
	}
	return p.db.Close()
}
