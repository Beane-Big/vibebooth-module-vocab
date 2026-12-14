import { ttsUrl } from "./api";

// 朗读：用模块自带的语音（英文 Kokoro v1.0，中文与中英混读 Kokoro v1.1-zh；后端合成 MP3 并存起来，全家共用）。
// 语音容器不可用时（独立模式没有语音容器，或者语音容器出错）退回浏览器自带的 speechSynthesis。
// 语速在播放时调（playbackRate，浏览器默认保持音调不变），同一句只存一份音频。
export const canSpeak = typeof window !== "undefined" && ("speechSynthesis" in window || "Audio" in window);
const canBrowserSpeak = typeof window !== "undefined" && "speechSynthesis" in window;

// 语言（口音）对应的模块声音，要和 tts/voices.py 一致。
const ttsVoice: Record<string, string> = { "en-US": "af_heart", "en-GB": "bf_emma", "zh-CN": "zf_001" };

// 语音容器不可用（503、断网）后这段时间内直接用浏览器朗读，不再每句都等它报错。
let ttsDownUntil = 0;

// 整个页面共用一个主 audio 元素：iPhone 上只有在点击里播放过的元素，之后才能在自动播放里继续出声。
const audio = typeof Audio !== "undefined" ? new Audio() : null;
// 独立的一次性查词发音音频元素：自动播放暂停期间查词朗读不会覆盖主 audio 的暂停进度。
const transientAudio = typeof Audio !== "undefined" ? new Audio() : null;
const silentMp3 =
  "data:audio/mpeg;base64,//OExAAAAAAAAAAAAFhpbmcAAAAPAAAABQAAATgAMzMzMzMzMzMzMzMzMzMzMzMzM2ZmZmZmZmZmZmZmZmZmZmZmZmZmmZmZmZmZmZmZmZmZmZmZmZmZmZnMzMzMzMzMzMzMzMzMzMzMzMzMzP//////////////////////////AAAAPExBTUUzLjEwMAR4AAAAAAAAAAAVCCQEUCEAAcwAAAE4P2jxnwAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA//MUxAAAAANIAAAAAExBTUUzLjEwMFVV//MUxAsAAANIAAAAAFVVVVVVVVVVVVVV//MUxBYAAANIAAAAAFVVVVVVVVVVVVVV//MUxCEAAANIAAAAAFVVVVVVVVVVVVVV//MUxCwAAANIAAAAAFVVVVVVVVVVVVVV";
// 解锁要在用户手势里调 play()。iPhone 上触摸时 pointerdown 不一定算手势，所以 click、touchend 也听；
// 某一次没解锁成功（play 被拒）就等下一次手势再试，成功后才移除监听。正在读或已暂停续播时不动它。
if (audio) {
  const events = ["pointerdown", "touchend", "click", "keydown"] as const;
  let unlocked = false;
  const unlock = () => {
    if (unlocked) return;
    if (current || !audio.paused) return;
    audio.src = silentMp3;
    audio
      .play()
      .then(() => {
        unlocked = true;
        for (const e of events) window.removeEventListener(e, unlock, true);
      })
      .catch(() => {});
  };
  for (const e of events) window.addEventListener(e, unlock, true);
}

let voices: SpeechSynthesisVoice[] = [];
function loadVoices() {
  voices = speechSynthesis.getVoices();
}
if (canBrowserSpeak) {
  loadVoices();
  speechSynthesis.addEventListener?.("voiceschanged", loadVoices);
}

function pickVoice(lang: string) {
  const exact = voices.filter((v) => v.lang.replace("_", "-") === lang);
  // 同语言里优先用系统的本地声音，断网也能读。
  return exact.find((v) => v.localService) ?? exact[0] ?? voices.find((v) => v.lang.startsWith(lang.slice(0, 2)));
}

// 后台预取队列：严格一次只预取一条，且在真实朗读正在等待音频时立刻让路，避免占满浏览器连接或堵住后端合成队列。
const prefetched = new Set<string>();
let prefetchQueue: string[] = [];
let prefetchCtrl: AbortController | null = null;
let prefetchRunning = false;
let prefetchGen = 0;

let activeFetches = 0;
const loadingListeners = new Set<(loading: boolean) => void>();
function emitLoading() {
  const loading = activeFetches > 0;
  for (const fn of loadingListeners) fn(loading);
}

export function onSpeechLoading(fn: (loading: boolean) => void) {
  loadingListeners.add(fn);
  fn(activeFetches > 0);
  return () => {
    loadingListeners.delete(fn);
  };
}

function abortPrefetch() {
  prefetchCtrl?.abort();
  prefetchCtrl = null;
}

export function clearPrefetch() {
  prefetchGen++;
  prefetchQueue = [];
  abortPrefetch();
}

function pumpPrefetch() {
  if (prefetchRunning || activeFetches > 0 || Date.now() < ttsDownUntil) return;
  while (prefetchQueue.length > 0 && prefetched.has(prefetchQueue[0])) {
    prefetchQueue.shift();
  }
  const url = prefetchQueue.shift();
  if (!url) return;
  const gen = prefetchGen;
  const ctrl = new AbortController();
  prefetchCtrl = ctrl;
  prefetchRunning = true;
  fetch(url, { signal: ctrl.signal, headers: { "X-Vocab-Prefetch": "1" } })
    .then(async (res) => {
      if (res.ok) {
        await res.arrayBuffer();
        prefetched.add(url);
      } else if (res.status === 503) {
        ttsDownUntil = Date.now() + 60_000;
      }
    })
    .catch((err) => {
      // 如果是因为真实朗读抢占而中断，且页面没切走，放回队头等朗读开始后再继续预取。
      if (err?.name === "AbortError" && gen === prefetchGen && !prefetched.has(url)) {
        prefetchQueue.unshift(url);
      }
    })
    .finally(() => {
      if (prefetchCtrl === ctrl) prefetchCtrl = null;
      prefetchRunning = false;
      if (activeFetches === 0) pumpPrefetch();
    });
}

type SpeechControl = {
  stop: () => void;
  pause: () => void;
  resume: () => void;
  browser: boolean;
};

// 正在读的这一句；支持暂停、精确续播与彻底停止。
let current: SpeechControl | null = null;
let paused = false;

// 自动学习是否正在进行：学习时长统计用它判断切到后台页签时是否继续计时。
let autoPlaying = false;
export function setAutoPlaying(on: boolean) {
  autoPlaying = on;
}
export function isAutoPlaying() {
  return autoPlaying;
}

// speak 读一段文字，读完（或出错、或被 stop 打断）时返回实际出声的秒数（已扣除中间暂停的时间，自动播放按它定停顿）。
// 最近一次开始或恢复朗读的时刻（performance.now），学习计时用它判断人还在不在（自动播放时不用碰屏幕）。
export let lastSpokenAt = 0;

export function speak(text: string, lang: string, rate = 1): Promise<number> {
  if (!text) return Promise.resolve(0);
  lastSpokenAt = performance.now();
  paused = false;
  current?.stop();
  const voice = ttsVoice[lang];
  return voice && audio && Date.now() >= ttsDownUntil ? speakTts(text, voice, lang, rate) : speakBrowser(text, lang, rate);
}

export function pauseSpeaking() {
  if (paused) return;
  paused = true;
  current?.pause();
}

export function resumeSpeaking() {
  if (!paused) return;
  paused = false;
  lastSpokenAt = performance.now();
  current?.resume();
}

// 下面两个函数在读完时返回实际出声秒数，没出声或被彻底打断时返回 0。

function speakTts(text: string, voice: string, lang: string, rate: number): Promise<number> {
  return new Promise((resolve) => {
    const reqUrl = ttsUrl(text, voice);
    const ctrl = new AbortController();
    let url = "";
    let done = false;
    let fetching = true;
    let readyToPlay = false;
    let started = false;
    let isPaused = false;
    let activeStart = 0;
    let elapsedMs = 0;

    abortPrefetch();
    activeFetches++;
    emitLoading();

    const endFetch = () => {
      if (!fetching) return;
      fetching = false;
      activeFetches = Math.max(0, activeFetches - 1);
      emitLoading();
      if (activeFetches === 0) pumpPrefetch();
    };

    const finish = (aborted = false) => {
      if (done) return;
      if (!aborted && started && !isPaused && activeStart > 0) {
        elapsedMs += Math.max(0, performance.now() - activeStart);
      }
      done = true;
      endFetch();
      ctrl.abort();
      audio!.onended = audio!.onerror = null;
      audio!.pause();
      if (url) URL.revokeObjectURL(url);
      if (current === control) current = null;
      resolve(aborted ? 0 : elapsedMs / 1000);
    };

    // 合成失败就用浏览器把这一句读完，不让自动播放卡住。
    const fallback = () => {
      if (done) return;
      done = true;
      endFetch();
      ctrl.abort();
      audio!.onended = audio!.onerror = null;
      if (url) URL.revokeObjectURL(url);
      if (current === control) current = null;
      speakBrowser(text, lang, rate).then(resolve);
    };

    const startPlayback = () => {
      if (done || isPaused || !readyToPlay) return;
      started = true;
      activeStart = performance.now();
      lastSpokenAt = activeStart;
      audio!
        .play()
        .catch((err) => {
          if (done || isPaused) return;
          if (err?.name === "NotAllowedError") finish(true);
          else {
            ttsDownUntil = Date.now() + 60_000;
            fallback();
          }
        });
    };

    const control: SpeechControl = {
      browser: false,
      stop: () => finish(true),
      pause: () => {
        if (done || isPaused) return;
        isPaused = true;
        if (started && !audio!.paused) {
          if (activeStart > 0) elapsedMs += Math.max(0, performance.now() - activeStart);
          activeStart = 0;
          audio!.pause();
        }
      },
      resume: () => {
        if (done || !isPaused) return;
        isPaused = false;
        if (readyToPlay) startPlayback();
      },
    };
    current = control;

    // 先用 fetch 取音频，能看出是语音容器不可用（503）还是只有这一句不行（502 等）；音频本身走浏览器缓存。
    fetch(reqUrl, { signal: ctrl.signal })
      .then(async (res) => {
        if (!res.ok) {
          if (res.status === 503) ttsDownUntil = Date.now() + 60_000;
          return fallback();
        }
        const blob = await res.blob();
        prefetched.add(reqUrl);
        if (done) return;
        endFetch();
        url = URL.createObjectURL(blob);
        audio!.src = url;
        audio!.playbackRate = rate;
        audio!.onended = () => finish(false);
        audio!.onerror = fallback;
        readyToPlay = true;
        if (paused || isPaused) {
          isPaused = true;
          return;
        }
        startPlayback();
      })
      .catch((err) => {
        if (done) return;
        endFetch();
        // 浏览器不让自动出声（还没点过页面）时就当这句读完了；断网等其他错误退回浏览器朗读。
        if (err?.name === "NotAllowedError") finish(true);
        else {
          ttsDownUntil = Date.now() + 60_000;
          fallback();
        }
      });
  });
}

// 有的浏览器不触发 onend，按字数估一个超时兜底；支持暂停与恢复。
function speakBrowser(text: string, lang: string, rate: number): Promise<number> {
  if (!canBrowserSpeak) return Promise.resolve(0);
  return new Promise((resolve) => {
    const u = new SpeechSynthesisUtterance(text);
    let done = false;
    let isPaused = false;
    let remainingMs = (1500 + 160 * text.length) / rate;
    let activeStart = performance.now();
    let elapsedMs = 0;
    let timer = 0;

    const finish = (aborted = false) => {
      if (done) return;
      if (!aborted && !isPaused && activeStart > 0) {
        elapsedMs += Math.max(0, performance.now() - activeStart);
      }
      done = true;
      clearTimeout(timer);
      u.onend = u.onerror = null;
      if (current === control) current = null;
      resolve(aborted ? 0 : elapsedMs / 1000);
    };

    const armTimer = () => {
      clearTimeout(timer);
      timer = window.setTimeout(() => finish(false), Math.max(50, remainingMs));
    };

    const control: SpeechControl = {
      browser: true,
      stop: () => {
        finish(true);
        speechSynthesis.cancel();
      },
      pause: () => {
        if (done || isPaused) return;
        isPaused = true;
        clearTimeout(timer);
        const delta = Math.max(0, performance.now() - activeStart);
        elapsedMs += delta;
        remainingMs = Math.max(50, remainingMs - delta);
        activeStart = 0;
        speechSynthesis.pause();
      },
      resume: () => {
        if (done || !isPaused) return;
        isPaused = false;
        activeStart = performance.now();
        lastSpokenAt = activeStart;
        armTimer();
        speechSynthesis.resume();
      },
    };
    current = control;

    u.lang = lang;
    u.rate = rate;
    const voice = pickVoice(lang);
    if (voice) u.voice = voice;
    u.onend = u.onerror = () => finish(false);
    armTimer();
    speechSynthesis.speak(u);
    if (paused) control.pause();
  });
}

// 查词弹窗等一次性朗读：使用独立音频通道，避免覆盖主播放器已暂停的音频进度。
let transientStop: (() => void) | null = null;
export function speakTransient(text: string, lang: string, rate = 1) {
  if (!text) return;
  lastSpokenAt = performance.now();
  transientStop?.();
  const voice = ttsVoice[lang];
  if (voice && transientAudio && Date.now() >= ttsDownUntil) {
    const reqUrl = ttsUrl(text, voice);
    const ctrl = new AbortController();
    let url = "";
    let done = false;
    const stop = () => {
      if (done) return;
      done = true;
      ctrl.abort();
      transientAudio.onended = transientAudio.onerror = null;
      transientAudio.pause();
      if (url) URL.revokeObjectURL(url);
      if (transientStop === stop) transientStop = null;
    };
    transientStop = stop;
    fetch(reqUrl, { signal: ctrl.signal })
      .then(async (res) => {
        if (!res.ok) {
          if (res.status === 503) ttsDownUntil = Date.now() + 60_000;
          throw new Error("tts failed");
        }
        const blob = await res.blob();
        prefetched.add(reqUrl);
        if (done) return;
        url = URL.createObjectURL(blob);
        transientAudio.src = url;
        transientAudio.playbackRate = rate;
        transientAudio.onended = transientAudio.onerror = stop;
        await transientAudio.play();
      })
      .catch(() => {
        stop();
        if (canBrowserSpeak && !current?.browser) {
          const u = new SpeechSynthesisUtterance(text);
          u.lang = lang;
          u.rate = rate;
          const v = pickVoice(lang);
          if (v) u.voice = v;
          speechSynthesis.speak(u);
        }
      });
    return;
  }
  if (canBrowserSpeak && !current?.browser) {
    const u = new SpeechSynthesisUtterance(text);
    u.lang = lang;
    u.rate = rate;
    const v = pickVoice(lang);
    if (v) u.voice = v;
    speechSynthesis.speak(u);
  }
}

// prefetch 把接下来要读的句子放进低优先级串行预取队列，不抢占当前播放。
export function prefetchSpeech(text: string, lang: string) {
  const voice = ttsVoice[lang];
  if (!text || !voice || Date.now() < ttsDownUntil) return;
  const url = ttsUrl(text, voice);
  if (prefetched.has(url) || prefetchQueue.includes(url)) return;
  prefetchQueue.push(url);
  pumpPrefetch();
}

// 车载蓝牙、蓝牙音箱在一段时间没有声音后会关掉音频通道，下一句开始时重新接上，开头有一段淡入，前几个字听不清；
// 拼读时一个词一个词地放，每个词都会这样。自动播放期间用 Web Audio 一直放一段极轻的噪声（约 -80 dB，听不到），
// 通道就一直开着。用噪声不用纯静音：有的设备检测到全零的数据也会当成没声音。朗读本身还是走 audio 元素，不受影响。
type AudioCtx = typeof AudioContext;
let awakeCtx: AudioContext | null = null;
let awakeNode: AudioBufferSourceNode | null = null;
export function keepAudioAwake(on: boolean) {
  const AC: AudioCtx | undefined = typeof window !== "undefined" ? (window.AudioContext ?? (window as unknown as { webkitAudioContext?: AudioCtx }).webkitAudioContext) : undefined;
  if (!AC) return;
  try {
    if (!on) {
      awakeNode?.stop();
      awakeNode?.disconnect();
      awakeNode = null;
      awakeCtx?.suspend().catch(() => {});
      return;
    }
    awakeCtx ??= new AC();
    awakeCtx.resume().catch(() => {});
    if (awakeNode) return;
    const ctx = awakeCtx;
    const buf = ctx.createBuffer(1, ctx.sampleRate, ctx.sampleRate);
    const data = buf.getChannelData(0);
    for (let i = 0; i < data.length; i++) data[i] = (Math.random() * 2 - 1) * 1e-4;
    awakeNode = ctx.createBufferSource();
    awakeNode.buffer = buf;
    awakeNode.loop = true;
    awakeNode.connect(ctx.destination);
    awakeNode.start();
  } catch {
    // 不支持 Web Audio 时照常朗读，只是没有这层保护。
  }
}

export function stopSpeaking() {
  paused = false;
  transientStop?.();
  current?.stop();
  if (canBrowserSpeak) speechSynthesis.cancel();
}

export const wait = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

// 中文释义朗读时去掉词性缩写（“v. 包括、组成” → “包括、组成”）；多条释义用中文分号连起来全部朗读。
export const plainZh = (zh: string) => zh.replace(/^[a-z]+\.\s*/, "").trim();
export const plainZhAll = (list: string[]) => list.map(plainZh).filter(Boolean).join("；");
