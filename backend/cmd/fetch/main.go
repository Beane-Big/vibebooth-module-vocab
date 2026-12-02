package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 构建期下载工具：支持 HTTP Range 断点续传（配合 BuildKit --mount=type=cache 超时重试不重下），
// 并在下载完成后校验 SHA256，无需在运行期镜像里额外安装 curl。
func main() {
	out := flag.String("out", "", "最终输出路径")
	cache := flag.String("cache", "", "断点续传缓存文件路径（可选）")
	wantHash := flag.String("sha256", "", "期望的 SHA256（可选）")
	retries := flag.Int("retries", 6, "断点续传最大重试次数")
	flag.Parse()

	rawURL := strings.TrimSpace(flag.Arg(0))
	if rawURL == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "用法: fetch [-cache path] [-sha256 hex] -out path <url>")
		os.Exit(2)
	}
	if !strings.HasPrefix(rawURL, "https://") && !strings.HasPrefix(rawURL, "http://") {
		fmt.Fprintln(os.Stderr, "下载失败: URL 必须是 HTTP(S) 地址")
		os.Exit(2)
	}

	partPath := *cache
	if partPath == "" {
		partPath = *out + ".part"
	}
	if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fatal(err)
	}

	want := strings.ToLower(strings.TrimSpace(*wantHash))
	if want != "" {
		if ok, _ := verifySHA256(partPath, want); ok {
			fmt.Fprintf(os.Stderr, "命中构建缓存: %s\n", partPath)
			if err := copyAtomic(partPath, *out); err != nil {
				fatal(err)
			}
			return
		}
	}

	var lastErr error
	for attempt := 1; attempt <= *retries; attempt++ {
		if err := downloadResume(rawURL, partPath, attempt); err != nil {
			lastErr = err
			fmt.Fprintf(os.Stderr, "下载中断（第 %d/%d 次）: %v\n", attempt, *retries, err)
			time.Sleep(time.Duration(min(attempt*2, 10)) * time.Second)
			continue
		}
		if want != "" {
			ok, got := verifySHA256(partPath, want)
			if !ok {
				// 文件损坏或服务端返回异常内容，删掉缓存后重试。
				_ = os.Remove(partPath)
				lastErr = fmt.Errorf("SHA256 不匹配: got %s, want %s", got, want)
				fmt.Fprintf(os.Stderr, "%v\n", lastErr)
				continue
			}
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		fatal(lastErr)
	}

	if err := copyAtomic(partPath, *out); err != nil {
		fatal(err)
	}
	if *cache == "" {
		_ = os.Remove(partPath)
	}
}

func downloadResume(rawURL, partPath string, attempt int) error {
	var offset int64
	if info, err := os.Stat(partPath); err == nil {
		offset = info.Size()
	}

	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 30 * time.Second,
			TLSHandshakeTimeout:   20 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
	}

	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "vibebooth-vocab-build/1.0")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// 416 表示本地大小已达到或超过远端文件长度，交给外层校验 SHA256。
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 {
		return nil
	}

	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		offset = 0
		flags |= os.O_TRUNC
	default:
		return fmt.Errorf("HTTP %s", resp.Status)
	}

	total := resp.ContentLength
	if total >= 0 {
		total += offset
	}
	fmt.Fprintf(os.Stderr, "下载 %s（已缓存 %.1f MB，总计 %.1f MB，第 %d 次）…\n",
		rawURL, float64(offset)/(1<<20), float64(max(total, 0))/(1<<20), attempt)

	f, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	buf := make([]byte, 256<<10)
	written := offset
	lastPrint := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
			if time.Since(lastPrint) >= 5*time.Second {
				lastPrint = time.Now()
				if total > 0 {
					fmt.Fprintf(os.Stderr, "  进度: %.1f / %.1f MB (%.0f%%)\n",
						float64(written)/(1<<20), float64(total)/(1<<20), float64(written)*100/float64(total))
				} else {
					fmt.Fprintf(os.Stderr, "  已下载: %.1f MB\n", float64(written)/(1<<20))
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	return f.Close()
}

func verifySHA256(path, want string) (bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return false, ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, ""
	}
	got := hex.EncodeToString(h.Sum(nil))
	return got == want, got
}

func copyAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "错误: %v\n", err)
	os.Exit(1)
}
