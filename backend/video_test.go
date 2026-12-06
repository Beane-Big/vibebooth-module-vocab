package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 验证成功才推进、共享进度重启恢复、旧任务重做不推进，以及末尾不越界。
func TestVideoSharedProgress(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	deck := &Deck{Words: make([]Word, 2598)}
	dir := t.TempDir()
	v := &videoExporter{deck: deck, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}
	if v.next != 1 || v.completed {
		t.Fatal("unexpected initial progress")
	}
	complete := func(from, count int, retry bool, renderErr error) *videoJob {
		t.Helper()
		id := int64(len(v.jobs) + 1)
		job := &videoJob{videoStatus: videoStatus{State: "running"}, ID: id, From: from, Count: count, Retry: retry, Words: []*Word{{W: "snapshot"}}, dir: filepath.Join(dir, strconv.FormatInt(id, 10))}
		if err := os.Mkdir(job.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(job.dir, "video.mp4"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		v.jobs = append([]*videoJob{job}, v.jobs...)
		v.finishLocked(job, renderErr)
		return job
	}
	first := complete(1, 20, false, nil)
	if v.next != 21 || first.State != "ready" || first.ExpiresAt == nil {
		t.Fatalf("first export: next=%d job=%+v", v.next, first)
	}
	complete(1, 20, true, nil)
	if v.next != 21 {
		t.Fatal("retry changed cursor")
	}
	complete(21, 20, false, errors.New("render failed"))
	if v.next != 21 {
		t.Fatal("failure advanced cursor")
	}
	complete(21, 20, false, nil)
	if v.next != 41 {
		t.Fatal("next export did not advance cursor")
	}
	complete(2581, 18, false, nil)
	if v.next != 2598 || !v.completed {
		t.Fatal("cursor exceeded deck end")
	}
	restored := &videoExporter{deck: deck, db: store.db, dir: dir}
	if err := restored.initialize(); err != nil {
		t.Fatal(err)
	}
	if restored.next != 2598 || !restored.completed || len(restored.jobs) != 5 || restored.jobs[0].Words[0].W != "snapshot" {
		t.Fatal("shared progress/history lost after restart")
	}
	for i := 1; i < len(restored.jobs); i++ {
		if restored.jobs[i-1].ID <= restored.jobs[i].ID {
			t.Fatal("history not newest first")
		}
	}
}

// 验证到期视频和重启中断任务会清除文件，但历史仍保留供重新生成。
func TestVideoExpiryAndInterruptedRecovery(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	dir := t.TempDir()
	v := &videoExporter{deck: &Deck{Words: make([]Word, 30)}, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	for id, state := range []string{"ready", "running"} {
		job := &videoJob{videoStatus: videoStatus{State: state}, ID: int64(id + 1), dir: filepath.Join(dir, strconv.FormatInt(int64(id+1), 10))}
		if id == 0 {
			job.ExpiresAt = &past
		}
		if err = os.Mkdir(job.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(job.dir, "video.mp4"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		v.jobs = append(v.jobs, job)
	}
	if err = v.saveLocked(); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(dir, "999"), 0700); err != nil {
		t.Fatal(err)
	}
	restored := &videoExporter{deck: v.deck, db: store.db, dir: dir}
	if err = restored.initialize(); err != nil {
		t.Fatal(err)
	}
	if restored.jobs[0].State != "expired" || restored.jobs[1].State != "failed" {
		t.Fatal("unexpected recovered states")
	}
	for _, job := range restored.jobs {
		if _, err = os.Stat(job.dir); !os.IsNotExist(err) {
			t.Fatal("expired/interrupted files remain")
		}
	}
	if _, err = os.Stat(filepath.Join(dir, "999")); !os.IsNotExist(err) {
		t.Fatal("orphan directory remains")
	}
	if restored.next != 1 {
		t.Fatal("restart advanced cursor")
	}
}

// 验证生成视频期间可以主动终止：杀死渲染进程组、清理中间目录、不推进进度，且终止后可继续新建任务。
func TestVideoCancelRunningExport(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()

	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()

	deck := &Deck{Words: []Word{{
		N:  1,
		W:  "apple",
		Zh: []string{"n. 苹果"},
		Ex: []Example{
			{En: "Eat an apple.", Zh: "吃一个苹果。"},
			{En: "The apple is red.", Zh: "这个苹果是红的。"},
		},
	}}}
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), deck, Dict{})
	dir := t.TempDir()
	v := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	// 没有正在运行的任务时，终止返回 409。
	idleResp := httptest.NewRecorder()
	v.stop(idleResp, httptest.NewRequest(http.MethodDelete, "/api/vocab/video", nil))
	if idleResp.Code != http.StatusConflict {
		t.Fatalf("expected 409 when idle, got %d", idleResp.Code)
	}

	// 模拟长时间渲染的 python 脚本，并拉起子进程以验证进程组一起被清理。
	childPIDFile := filepath.Join(t.TempDir(), "child.pid")
	renderer := filepath.Join(t.TempDir(), "fake-renderer.py")
	script := "import subprocess, sys, time\n" +
		"p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(60)'])\n" +
		"open(" + strconv.Quote(childPIDFile) + ", 'w').write(str(p.pid))\n" +
		"time.sleep(60)\n"
	if err = os.WriteFile(renderer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_RENDERER", renderer)

	startResp := httptest.NewRecorder()
	v.start(startResp, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"from":1,"count":1}`)))
	if startResp.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", startResp.Code, startResp.Body)
	}

	// 等待渲染脚本启动并写入子进程 PID。
	deadline := time.Now().Add(5 * time.Second)
	var childPID int
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(childPIDFile); err == nil && len(raw) > 0 {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil {
				childPID = pid
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childPID == 0 {
		t.Fatal("renderer did not start in time")
	}

	stopResp := httptest.NewRecorder()
	v.stop(stopResp, httptest.NewRequest(http.MethodDelete, "/api/vocab/video", nil))
	if stopResp.Code != http.StatusNoContent {
		t.Fatalf("stop: %d %s", stopResp.Code, stopResp.Body)
	}

	v.mu.Lock()
	running := v.running
	next := v.next
	job := v.jobs[0]
	v.mu.Unlock()
	if running {
		t.Fatal("exporter still marked running after stop")
	}
	if next != 1 {
		t.Fatalf("cancel advanced cursor to %d", next)
	}
	if job.State != "canceled" {
		t.Fatalf("expected canceled state, got %s", job.State)
	}
	if _, err = os.Stat(job.dir); !os.IsNotExist(err) {
		t.Fatal("canceled job directory was not removed")
	}

	// 验证子进程也已退出（等待内核回收极短时间）。
	killDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(killDeadline) {
		if err := syscall.Kill(childPID, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(childPID, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("child process %d still alive after cancel: %v", childPID, err)
	}

	// 重启恢复后仍保留 canceled 状态。
	restored := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = restored.initialize(); err != nil {
		t.Fatal(err)
	}
	if len(restored.jobs) != 1 || restored.jobs[0].State != "canceled" || restored.next != 1 {
		t.Fatalf("unexpected restored state after cancel: next=%d jobs=%+v", restored.next, restored.jobs)
	}
}

// 验证自定义视频名称、可选拼接词序号范围、下载头编码以及重试复用名称。
func TestVideoCustomNameAndDownloadHeader(t *testing.T) {
	if got := sanitizeVideoName("  每日背单词.MP4  "); got != "每日背单词" {
		t.Fatalf("sanitize .mp4: got %q", got)
	}
	if got := sanitizeVideoName(`a/b\c:d*e?f"g<h>i|j`); got != "abcdefghij" {
		t.Fatalf("sanitize invalid chars: got %q", got)
	}
	if got := videoDownloadDisposition(7, ""); got != `attachment; filename="vocab-7.mp4"` {
		t.Fatalf("default disposition: got %q", got)
	}
	if got := videoDownloadDisposition(7, "daily-1-5"); got != `attachment; filename="daily-1-5.mp4"; filename*=UTF-8''daily-1-5.mp4` {
		t.Fatalf("ascii disposition: got %q", got)
	}
	if got := videoDownloadDisposition(7, "高频词-1-20"); !strings.Contains(got, `filename="vocab-7.mp4"`) || !strings.Contains(got, `filename*=UTF-8''%E9%AB%98%E9%A2%91%E8%AF%8D-1-20.mp4`) {
		t.Fatalf("unicode disposition: got %q", got)
	}

	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	words := make([]Word, 25)
	for i := range words {
		words[i] = Word{
			N:  i + 1,
			W:  "apple",
			Zh: []string{"n. 苹果"},
			Ex: []Example{
				{En: "Eat an apple.", Zh: "吃一个苹果。"},
				{En: "The apple is red.", Zh: "这个苹果是红的。"},
			},
		}
	}
	deck := &Deck{Words: words}
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), deck, Dict{})
	dir := t.TempDir()
	v := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	// 验证不拼接范围时保持原名称，拼接范围时追加 -from-to，并在下载头中生效。
	cases := []struct {
		body     string
		wantName string
	}{
		{`{"from":1,"count":10,"name":"高频词","appendRange":false}`, "高频词"},
		{`{"from":11,"count":10,"name":"高频词","appendRange":true}`, "高频词-11-20"},
		{`{"from":21,"count":5,"name":"","appendRange":true}`, ""},
	}
	t.Setenv("VIDEO_RENDERER", filepath.Join(t.TempDir(), "missing.py"))
	for i, tc := range cases {
		rec := httptest.NewRecorder()
		v.start(rec, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(tc.body)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("case %d start: %d %s", i, rec.Code, rec.Body)
		}
		v.mu.Lock()
		done := v.done
		job := v.jobs[0]
		v.mu.Unlock()
		if done != nil {
			<-done
		}
		if job.Name != tc.wantName {
			t.Fatalf("case %d: want name %q, got %q", i, tc.wantName, job.Name)
		}
	}

	// 准备就绪后验证下载接口返回正确的 Content-Disposition。
	v.mu.Lock()
	job := v.jobs[1] // 高频词-11-20
	job.State = "ready"
	if err = os.MkdirAll(job.dir, 0700); err != nil {
		v.mu.Unlock()
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(job.dir, "video.mp4"), []byte("mp4"), 0600); err != nil {
		v.mu.Unlock()
		t.Fatal(err)
	}
	v.mu.Unlock()

	dl := httptest.NewRecorder()
	v.download(dl, httptest.NewRequest(http.MethodGet, "/api/vocab/video/file?id="+strconv.FormatInt(job.ID, 10)+"&download=1", nil))
	if dl.Code != http.StatusOK {
		t.Fatalf("download: %d %s", dl.Code, dl.Body)
	}
	if got := dl.Header().Get("Content-Disposition"); !strings.Contains(got, "%E9%AB%98%E9%A2%91%E8%AF%8D-11-20.mp4") {
		t.Fatalf("unexpected download header: %q", got)
	}
}

// 验证删除未过期与已过期任务、拒绝删除运行中任务，以及章节信息加载与持久化。
func TestVideoDeleteAndChapters(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()

	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()

	deck := &Deck{Words: []Word{{
		N:  1,
		W:  "apple",
		Zh: []string{"n. 苹果"},
		Ex: []Example{
			{En: "Eat an apple.", Zh: "吃一个苹果。"},
			{En: "The apple is red.", Zh: "这个苹果是红的。"},
		},
	}}}
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), deck, Dict{})
	dir := t.TempDir()
	v := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	// 模拟渲染器：验证 page.json 携带起始词序号 from，join 时读取 words.json 输出 video.mp4 与 chapters.json。
	renderer := filepath.Join(t.TempDir(), "fake-renderer.py")
	script := "import json, pathlib, sys\n" +
		"if sys.argv[1] == 'page':\n" +
		"    page = json.loads(pathlib.Path('page.json').read_text(encoding='utf-8'))\n" +
		"    assert page['from'] == 1, page\n" +
		"elif sys.argv[1] == 'join':\n" +
		"    meta = json.loads(pathlib.Path('words.json').read_text(encoding='utf-8'))\n" +
		"    pathlib.Path('chapters.json').write_text(json.dumps([{'start': 0, 'end': 12.5, 'title': f\"{meta['from']}. {meta['words'][0]}\"}]), encoding='utf-8')\n" +
		"    pathlib.Path('video.mp4').write_bytes(b'mp4')\n"
	if err = os.WriteFile(renderer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_RENDERER", renderer)

	startResp := httptest.NewRecorder()
	v.start(startResp, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"from":1,"count":1}`)))
	if startResp.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", startResp.Code, startResp.Body)
	}
	v.mu.Lock()
	done := v.done
	v.mu.Unlock()
	if done != nil {
		<-done
	}

	v.mu.Lock()
	readyJob := v.jobs[0]
	v.mu.Unlock()
	if readyJob.State != "ready" || len(readyJob.Chapters) != 1 || readyJob.Chapters[0].Title != "1. apple" {
		t.Fatalf("unexpected ready job chapters: %+v", readyJob)
	}

	// 添加一条已过期和一条运行中记录测试删除边界。
	expiredJob := &videoJob{videoStatus: videoStatus{State: "expired"}, ID: 2, dir: filepath.Join(dir, "2")}
	runningJob := &videoJob{videoStatus: videoStatus{State: "running"}, ID: 3, dir: filepath.Join(dir, "3")}
	v.mu.Lock()
	v.jobs = append([]*videoJob{runningJob, expiredJob}, v.jobs...)
	if err = v.saveLocked(); err != nil {
		v.mu.Unlock()
		t.Fatal(err)
	}
	v.mu.Unlock()

	callRemove := func(id string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/vocab/video/"+id, nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		v.remove(rec, req)
		return rec.Code
	}
	if code := callRemove("999"); code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown id, got %d", code)
	}
	if code := callRemove("3"); code != http.StatusConflict {
		t.Fatalf("expected 409 for running job, got %d", code)
	}
	if code := callRemove("2"); code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting expired job, got %d", code)
	}
	if code := callRemove("1"); code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting ready job, got %d", code)
	}
	if _, err = os.Stat(readyJob.dir); !os.IsNotExist(err) {
		t.Fatal("deleted ready job dir still exists")
	}

	// 重启后仅剩未删除的记录。
	restored := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = restored.initialize(); err != nil {
		t.Fatal(err)
	}
	if len(restored.jobs) != 1 || restored.jobs[0].ID != 3 {
		t.Fatalf("unexpected jobs after restart: %+v", restored.jobs)
	}
}

// 验证批量提交多任务：按提交顺序依次渲染、校验最大数量上限、可单独取消排队任务，以及批量终止。
func TestVideoBatchSequentialQueue(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()

	words := make([]Word, 30)
	for i := range words {
		words[i] = Word{
			N:  i + 1,
			W:  "apple",
			Zh: []string{"n. 苹果"},
			Ex: []Example{
				{En: "Eat an apple.", Zh: "吃一个苹果。"},
				{En: "The apple is red.", Zh: "这个苹果是红的。"},
			},
		}
	}
	deck := &Deck{Words: words}
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), deck, Dict{})
	dir := t.TempDir()
	v := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	// 超过 maxVideoBatchJobs（10）时拒绝入队。
	var overItems []string
	for i := 0; i < maxVideoBatchJobs+1; i++ {
		overItems = append(overItems, `{"from":1,"count":1}`)
	}
	overRec := httptest.NewRecorder()
	v.start(overRec, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"items":[`+strings.Join(overItems, ",")+`]}`)))
	if overRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when exceeding maxBatch, got %d %s", overRec.Code, overRec.Body)
	}

	// 模拟渲染器：记录每次 join 的起始词序号，用于验证严格按顺序同步执行。
	orderLog := filepath.Join(t.TempDir(), "order.log")
	renderer := filepath.Join(t.TempDir(), "fake-batch-renderer.py")
	script := "import json, pathlib, sys\n" +
		"if sys.argv[1] == 'join':\n" +
		"    meta = json.loads(pathlib.Path('words.json').read_text(encoding='utf-8'))\n" +
		"    with open(" + strconv.Quote(orderLog) + ", 'a', encoding='utf-8') as f:\n" +
		"        f.write(str(meta['from']) + '\\n')\n" +
		"    pathlib.Path('video.mp4').write_bytes(b'mp4')\n"
	if err = os.WriteFile(renderer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_RENDERER", renderer)

	body := `{"items":[
		{"from":1,"count":2,"name":"词汇","appendRange":true},
		{"from":3,"count":2,"name":"词汇","appendRange":true},
		{"from":5,"count":2,"name":"词汇","appendRange":false}
	]}`
	rec := httptest.NewRecorder()
	v.start(rec, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("batch start: %d %s", rec.Code, rec.Body)
	}

	v.mu.Lock()
	done := v.done
	v.mu.Unlock()
	if done != nil {
		<-done
	}

	rawOrder, err := os.ReadFile(orderLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(rawOrder)); got != "1\n3\n5" {
		t.Fatalf("expected sequential order 1,3,5, got %q", got)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.running || v.next != 7 || len(v.jobs) != 3 {
		t.Fatalf("unexpected state after batch: running=%v next=%d jobs=%d", v.running, v.next, len(v.jobs))
	}
	// v.jobs 最新在前：index 0 是第 3 条（词汇），index 1 是第 2 条（词汇-3-4），index 2 是第 1 条（词汇-1-2）。
	wantNames := []string{"词汇", "词汇-3-4", "词汇-1-2"}
	for i, want := range wantNames {
		if v.jobs[i].State != "ready" || v.jobs[i].Name != want {
			t.Fatalf("job[%d]: want ready/%q, got %s/%q", i, want, v.jobs[i].State, v.jobs[i].Name)
		}
	}
}

// 验证视频导出单词页会朗读全部中文释义（去掉词性后用中文分号连接）。
func TestVideoWordReadsAllChineseMeanings(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()

	var zhTexts []string
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Text, Voice string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Voice == "zf_001" {
			zhTexts = append(zhTexts, body.Text)
		}
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()

	deck := &Deck{Words: []Word{{
		N:  1,
		W:  "fair",
		Zh: []string{"n. 展览会、市集", "a. 公平的、合理的", "adv. 公平地"},
		Ex: []Example{
			{En: "That is fair.", Zh: "这很公平。"},
			{En: "We went to the fair.", Zh: "我们去了市集。"},
		},
	}}}
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), deck, Dict{})
	v := &videoExporter{deck: deck, speech: speech, db: store.db, dir: t.TempDir()}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	renderer := filepath.Join(t.TempDir(), "fake-renderer.py")
	script := "import pathlib, sys\nif sys.argv[1] == 'join': pathlib.Path('video.mp4').write_bytes(b'mp4')\n"
	if err = os.WriteFile(renderer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_RENDERER", renderer)

	rec := httptest.NewRecorder()
	v.start(rec, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"from":1,"count":1}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	v.mu.Lock()
	done := v.done
	v.mu.Unlock()
	if done != nil {
		<-done
	}

	want := "展览会、市集；公平的、合理的；公平地"
	if len(zhTexts) == 0 || zhTexts[0] != want {
		t.Fatalf("expected word page TTS %q, got %v", want, zhTexts)
	}
}

// 验证制作视频默认词数、名称和是否拼接词序号范围会按最后一次新建任务同步到后端、重启恢复，且兼容无 Defaults 的老数据。
func TestVideoDefaultsSync(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()

	words := make([]Word, 40)
	for i := range words {
		words[i] = Word{
			N:  i + 1,
			W:  "apple",
			Zh: []string{"n. 苹果"},
			Ex: []Example{
				{En: "Eat an apple.", Zh: "吃一个苹果。"},
				{En: "The apple is red.", Zh: "这个苹果是红的。"},
			},
		}
	}
	deck := &Deck{Words: words}
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), deck, Dict{})
	dir := t.TempDir()
	v := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	readState := func(exp *videoExporter) videoState {
		t.Helper()
		rec := httptest.NewRecorder()
		exp.status(rec, httptest.NewRequest(http.MethodGet, "/api/vocab/video", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status: %d %s", rec.Code, rec.Body)
		}
		var st videoState
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// 初始默认值：词数 20，名称空，不拼接范围。
	if got := readState(v).Defaults; got != (videoDefaults{Count: defaultVideoCount}) {
		t.Fatalf("initial defaults: got %+v", got)
	}

	renderer := filepath.Join(t.TempDir(), "fake-renderer.py")
	script := "import pathlib, sys\nif sys.argv[1] == 'join': pathlib.Path('video.mp4').write_bytes(b'mp4')\n"
	if err = os.WriteFile(renderer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_RENDERER", renderer)

	waitDone := func() {
		v.mu.Lock()
		done := v.done
		v.mu.Unlock()
		if done != nil {
			<-done
		}
	}

	// 批量提交：默认值应取最后一条任务的词数、原始名称（不含自动拼接的范围）和 appendRange。
	batchBody := `{"items":[
		{"from":1,"count":5,"name":"第一批","appendRange":false},
		{"from":6,"count":8,"name":"高频词","appendRange":true}
	]}`
	rec := httptest.NewRecorder()
	v.start(rec, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(batchBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("batch start: %d %s", rec.Code, rec.Body)
	}
	waitDone()

	wantDefaults := videoDefaults{Count: 8, Name: "高频词", AppendRange: true}
	if got := readState(v).Defaults; got != wantDefaults {
		t.Fatalf("after batch: want %+v, got %+v", wantDefaults, got)
	}

	// 重做较早的 5 词任务，不应覆盖最后一次新建任务的默认值。
	retryRec := httptest.NewRecorder()
	v.start(retryRec, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"retryID":1}`)))
	if retryRec.Code != http.StatusAccepted {
		t.Fatalf("retry start: %d %s", retryRec.Code, retryRec.Body)
	}
	waitDone()
	if got := readState(v).Defaults; got != wantDefaults {
		t.Fatalf("after retry: want %+v, got %+v", wantDefaults, got)
	}

	// 重启后从 SQLite 恢复默认值。
	restored := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = restored.initialize(); err != nil {
		t.Fatal(err)
	}
	if got := readState(restored).Defaults; got != wantDefaults {
		t.Fatalf("after restart: want %+v, got %+v", wantDefaults, got)
	}

	// 兼容老数据：库中仅有旧版 JSON（无 Defaults 字段）时，从最近一条非重做任务反推。
	legacy := `{"Next":14,"Completed":false,"Jobs":[{"job":{"state":"ready","id":2,"from":6,"count":8,"name":"高频词-6-13","retry":false},"words":[]}]}`
	if _, err = store.db.Exec("UPDATE video_exports SET data=? WHERE id=1", legacy); err != nil {
		t.Fatal(err)
	}
	migrated := &videoExporter{deck: deck, speech: speech, db: store.db, dir: dir}
	if err = migrated.initialize(); err != nil {
		t.Fatal(err)
	}
	if got := readState(migrated).Defaults; got != wantDefaults {
		t.Fatalf("legacy migration: want %+v, got %+v", wantDefaults, got)
	}
}

// 验证失败或终止的任务点击重做时，会从当前词库刷新词条与例句（避免升级修复词库后仍复用坏掉的旧快照）；
// 已过期（曾经成片）的任务重做仍保留历史词表快照。
func TestVideoRetryFailedRefreshesDeckWords(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "video.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()

	var seen []string
	tts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Text, Voice string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, body.Text)
		w.Write([]byte("fake-mp3"))
	}))
	defer tts.Close()

	updatedDeck := &Deck{Words: []Word{{
		N:  1,
		W:  "cool",
		Zh: []string{"a. 凉爽的"},
		Ex: []Example{
			{En: "The morning air felt fresh and cool.", Zh: "清晨的空气清新而凉爽。"},
			{En: "Do you think of me as a cool guy?", Zh: "你觉得我是个酷哥吗？"},
		},
	}}}
	speech := newSpeaker(tts.URL, filepath.Join(t.TempDir(), "tts"), updatedDeck, Dict{})
	dir := t.TempDir()
	v := &videoExporter{deck: updatedDeck, speech: speech, db: store.db, dir: dir}
	if err = v.initialize(); err != nil {
		t.Fatal(err)
	}

	staleWord := &Word{
		N:  1,
		W:  "cool",
		Zh: []string{"a. 凉爽的"},
		Ex: []Example{
			{En: "The Baha'i Faith is a very cool religion.", Zh: "巴哈伊信仰是个很棒的宗教。"},
			{En: "Do you think of me as a cool guy?", Zh: "你觉得我是个酷哥吗？"},
		},
	}
	v.jobs = []*videoJob{
		{videoStatus: videoStatus{State: "failed"}, ID: 2, From: 1, Count: 1, Words: []*Word{staleWord}, dir: filepath.Join(dir, "2")},
		{videoStatus: videoStatus{State: "expired"}, ID: 1, From: 1, Count: 1, Words: []*Word{staleWord}, dir: filepath.Join(dir, "1")},
	}

	renderer := filepath.Join(t.TempDir(), "fake-renderer.py")
	script := "import pathlib, sys\nif sys.argv[1] == 'join': pathlib.Path('video.mp4').write_bytes(b'mp4')\n"
	if err = os.WriteFile(renderer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_RENDERER", renderer)

	waitDone := func() {
		v.mu.Lock()
		done := v.done
		v.mu.Unlock()
		if done != nil {
			<-done
		}
	}

	// 重做失败任务（ID 2）：必须用新词库例句，不再发送旧快照里的 baha'i。
	retryFailed := httptest.NewRecorder()
	v.start(retryFailed, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"retryID":2}`)))
	if retryFailed.Code != http.StatusAccepted {
		t.Fatalf("retry failed job: %d %s", retryFailed.Code, retryFailed.Body)
	}
	waitDone()
	for _, text := range seen {
		if strings.Contains(strings.ToLower(text), "baha'i") {
			t.Fatalf("retrying failed job still used stale snapshot text: %q", text)
		}
	}
	if v.jobs[0].Words[0].Ex[0].En != "The morning air felt fresh and cool." {
		t.Fatalf("retrying failed job did not refresh word snapshot: %+v", v.jobs[0].Words[0].Ex[0])
	}

	// 重做已过期任务（ID 1）：仍保留旧快照，不改变曾经成片的词表内容。
	retryExpired := httptest.NewRecorder()
	v.start(retryExpired, httptest.NewRequest(http.MethodPost, "/api/vocab/video", strings.NewReader(`{"retryID":1}`)))
	if retryExpired.Code != http.StatusAccepted {
		t.Fatalf("retry expired job: %d %s", retryExpired.Code, retryExpired.Body)
	}
	waitDone()
	if v.jobs[0].Words[0].Ex[0].En != "The Baha'i Faith is a very cool religion." {
		t.Fatalf("retrying expired job should keep snapshot, got %+v", v.jobs[0].Words[0].Ex[0])
	}
}





