package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// 朗读：通过平台内网调用共享语音模块 tts（optional 依赖）。
// 仅放行词库里的词、例句、词典词条及中文释义/翻译，避免任意文本滥用接口；
// tts 模块未安装或不可用时返回 503，前端自动退回浏览器自带朗读。

var ttsVoices = map[string]bool{"af_heart": false, "bf_emma": false, "zf_001": true}

const sampleText = "The course comprises ten lessons."

var (
	errTTSDown   = errors.New("朗读服务不可用")
	errTTSFailed = errors.New("这一句合成失败")
)

type speaker struct {
	url    string
	texts  map[string]bool
	zh     map[string]bool
	client *http.Client
}

var wordRe = regexp.MustCompile(`(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?(?:st|nd|rd|th)?|[a-z]+(?:['’-][a-z]+)*`)
var posRe = regexp.MustCompile(`^[a-z]+\.\s*`)

func plainZhAll(list []string) string {
	parts := make([]string, 0, len(list))
	for _, item := range list {
		if s := strings.TrimSpace(posRe.ReplaceAllString(item, "")); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "；")
}

func newSpeaker(url string, deck *Deck, dict Dict) *speaker {
	texts := map[string]bool{sampleText: true}
	zh := map[string]bool{}
	for _, w := range deck.Words {
		texts[w.W] = true
		if s := plainZhAll(w.Zh); s != "" {
			zh[s] = true
		}
		for _, e := range w.Ex {
			texts[e.En] = true
			zh[e.Zh] = true
			for _, t := range wordRe.FindAllString(strings.ToLower(e.En), -1) {
				texts[strings.Trim(t, "'")] = true
			}
		}
	}
	for w := range dict {
		texts[w] = true
	}
	return &speaker{
		url:    strings.TrimRight(url, "/"),
		texts:  texts,
		zh:     zh,
		client: &http.Client{Timeout: 60 * time.Second},
	}
}

func (s *speaker) normalize(text string, zh bool) (string, bool) {
	text = strings.TrimSpace(text)
	if zh {
		return text, s.zh[text]
	}
	if s.texts[text] {
		return text, true
	}
	if w := strings.ToLower(strings.Trim(text, "'")); s.texts[w] {
		return w, true
	}
	return "", false
}

func (s *speaker) audioWithPriority(ctx context.Context, voice, text string, prefetch bool, ifNoneMatch string) ([]byte, string, bool, error) {
	body, _ := json.Marshal(map[string]string{"text": text, "voice": voice})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+"/api/tts/ext/v1/synthesize", bytes.NewReader(body))
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if prefetch {
		req.Header.Set("X-TTS-Prefetch", "1")
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		return nil, "", false, fmt.Errorf("%w: %v", errTTSDown, err)
	}
	defer resp.Body.Close()
	etag := resp.Header.Get("ETag")
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, "", false, errTTSDown
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil || resp.StatusCode != http.StatusOK || len(data) == 0 {
		return nil, "", false, fmt.Errorf("%w: %s %v", errTTSFailed, resp.Status, err)
	}
	return data, etag, false, nil
}

func (s *speaker) register(api *http.ServeMux) {
	api.HandleFunc("GET /api/vocab/tts", func(w http.ResponseWriter, r *http.Request) {
		voice := r.URL.Query().Get("voice")
		zh, known := ttsVoices[voice]
		text, ok := s.normalize(r.URL.Query().Get("text"), zh)
		if !known || !ok {
			writeError(w, http.StatusBadRequest, "没有这个声音，或者这段文字不在词库里")
			return
		}
		prefetch := r.Header.Get("X-Vocab-Prefetch") == "1"
		data, etag, notModified, err := s.audioWithPriority(r.Context(), voice, text, prefetch, r.Header.Get("If-None-Match"))
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return
		case errors.Is(err, errTTSDown):
			slog.Warn("连不上共享语音模块", "err", err)
			writeError(w, http.StatusServiceUnavailable, "朗读服务不可用")
			return
		case errors.Is(err, errTTSFailed):
			slog.Warn("合成语音失败", "text", text, "err", err)
			writeError(w, http.StatusBadGateway, "这一句合成失败")
			return
		}
		if fail(w, err) {
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		// 走 ETag 协商缓存：命中时返回 304 零流量；独立升级 tts 模块后 ETag 变化，浏览器自动刷新音频。
		w.Header().Set("Cache-Control", "private, no-cache")
		if notModified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(data)
	})
}
