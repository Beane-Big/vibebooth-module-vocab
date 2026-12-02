# 背单词的英文朗读服务，用 onnxruntime 在 CPU 上合成英文语音（Kokoro-82M v1.0，Apache 2.0）：
#   - 文字先用 misaki（Kokoro 官方的英文注音，Apache 2.0）转成音素：它有自己的美音、英音词典，
#     按 spaCy 标出的词性挑同形词的读音；词典里没有的词（多是人名）交给 espeak-ng。
#   - 普通单词保持 Kokoro 原生直出与默认裁剪（避免强加句点或句级风格向量带来多余尾音）；
#     仅定向修复美音 af_heart 词尾 ʤ/ʧ 吞音（如 large 的 /dʒ/）以及孤立功能词（如 they、a、an、than）的弱读/失真。
#   - 中文（含中英混读）已改为离线预生成的只读音频包 zh-audio.db（Qwen3-TTS Serena），由后端零延迟直出，不再经过本容器。
# 只在模块内部网络里给后端调用，不对外，也不做缓存：后端把合成好的音频存在卷里，同一句只合成一次。
import io
import json
import os
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import numpy as np
import soundfile as sf
from kokoro_onnx import Kokoro
from misaki import en, espeak

from voices import VOICES

MODEL_DIR = os.environ.get("MODEL_DIR", "/models")
MAX_TEXT = 500

kokoro = Kokoro(f"{MODEL_DIR}/model.onnx", f"{MODEL_DIR}/voices.npz")
g2p = {b: en.G2P(british=b, fallback=espeak.EspeakFallback(british=b), unk="") for b in (False, True)}

# onnxruntime 一次合成就会用满所有核，同时合成几句并不更快，所以一次只合成一句。
lock = threading.Lock()

# 孤立英文单词（拼读 / 查词 / 单词页）时，misaki 会把部分功能词按句内弱读输出（如 a→ɐ、an→ɐn、than→ðən、they→ðA），
# 这里强制转为词典标准强读音素，避免单读发虚或读偏。
STANDALONE_WORD_RE = re.compile(r"^[A-Za-z0-9'’-]+$")
ENGLISH_VOWELS = frozenset("AIOQWYaiuæɑɒɔəɛɜɪʊʌᵻ")
STANDALONE_OVERRIDES = {
    False: {"a": "ˈA", "an": "ˈæn", "am": "ˈæm", "the": "ðˈə", "than": "ðˈæn"},
    True: {"a": "ˈA", "an": "ˈan", "am": "ˈam", "the": "ðˈə", "than": "ðˈan"},
}
# 仅对极少数在极短风格向量上明显读偏的孤立词（目前实测仅 they）复用中短句风格行，绝不波及普通单词。
SHORT_STYLE_WORDS = frozenset({"they"})


def english_phonemes(text: str, british: bool) -> tuple[str, bool]:
    single_word = bool(STANDALONE_WORD_RE.fullmatch(text))
    low = text.lower()
    overrides = STANDALONE_OVERRIDES[british]
    if single_word and low in overrides:
        phonemes = overrides[low]
    else:
        phonemes, _ = g2p[british](text)
        if not phonemes:
            raise ValueError(f"English G2P produced no phonemes for {text!r}")
        if single_word and "ˈ" not in phonemes and any(c in ENGLISH_VOWELS for c in phonemes):
            # 孤立功能词（they、he、we、you、to、for、of、go、with 等）在词典中无主重音，
            # 补上主重音使单读清晰饱满，和词典音标一致。
            phonemes = en.apply_stress(phonemes, 2)
    # Kokoro 上游已知缺陷（hexgrad/kokoro #284）：
    # af_heart 在孤立单词结尾遇到紧缩塞擦音 ʤ（如 large/age/bridge/change）或 ʧ（如 catch/match）时尾音能量几乎归零；
    # 拆成标准两字符 dʒ / tʃ 可恢复完整尾音（bf_emma 原本正常且拆分会反向劣化，故仅针对美音 af_heart）。
    if single_word and not british:
        if phonemes.endswith("ʤ"):
            phonemes = phonemes[:-1] + "dʒ"
        elif phonemes.endswith("ʧ"):
            phonemes = phonemes[:-1] + "tʃ"
    # 不给孤立单词额外追加句点 "."，避免 Kokoro 在单词末尾合成句末呼气尾音。
    return phonemes, single_word


def _style_row(voice: str, row: int):
    style_table = kokoro.get_voice_style(voice)
    idx = min(row, len(style_table) - 1)
    return np.repeat(style_table[idx : idx + 1], len(style_table), axis=0)


def english_audio(text: str, voice: str):
    british = VOICES[voice]
    phonemes, single_word = english_phonemes(text, british)
    # 普通英文单词与整句全部保持原生 voice + trim=True（与 0.7.7 一致），杜绝风格向量跨长度错配带来的 s 类尾音；
    # 仅对 SHORT_STYLE_WORDS（如 they）定向使用稳定风格行。
    voice_arg = _style_row(voice, 16) if (single_word and text.lower() in SHORT_STYLE_WORDS) else voice
    samples, rate = kokoro.create(phonemes, voice=voice_arg, is_phonemes=True, trim=True)
    if len(samples) == 0:
        raise ValueError("English speech produced no audio")
    return samples, rate


def synthesize(text: str, voice: str) -> bytes:
    t0 = time.monotonic()
    with lock:
        t1 = time.monotonic()
        audio, rate = english_audio(text, voice)
    buf = io.BytesIO()
    # 默认 MP3 码率仅约 63 kbps，高频齿音易发糊；固定 128 kbps（CONSTANT + 0.2）在极小体积下保持清脆人声。
    sf.write(buf, audio, rate, format="MP3", bitrate_mode="CONSTANT", compression_level=0.2)
    dt = time.monotonic() - t1
    wait_dt = t1 - t0
    if dt >= 0.8 or wait_dt >= 0.5:
        print(f"TTS {voice} ({len(text)} chars): synth={dt:.2f}s wait={wait_dt:.2f}s", flush=True)
    return buf.getvalue()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/health":
            self.reply(200, b'{"status":"ok"}', "application/json")
        else:
            self.reply(404, b"not found")

    # POST /speak {"text": "...", "voice": "af_heart"} → MP3（voice 是 VOICES 里的名字）
    def do_POST(self):
        if self.path != "/speak":
            return self.reply(404, b"not found")
        try:
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
            text, voice = str(body["text"]).strip(), body["voice"]
        except (ValueError, KeyError, TypeError):
            return self.reply(400, b"bad request")
        if voice not in VOICES or not text or len(text) > MAX_TEXT:
            return self.reply(400, b"bad voice or text")
        try:
            self.reply(200, synthesize(text, voice), "audio/mpeg")
        except Exception as e:  # 合成失败只影响这一句，后端会退回浏览器朗读
            self.log_error("合成失败 %r: %s", text, e)
            self.reply(500, b"synthesis failed")

    def reply(self, code: int, data: bytes, ctype: str = "text/plain; charset=utf-8"):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


if __name__ == "__main__":
    # 先合成几句，把模型和词典都加载好，第一次朗读不用等。
    synthesize("Ready.", "af_heart")
    synthesize("large", "af_heart")
    synthesize("they", "af_heart")
    print("vocab-tts 已启动，端口 8880", flush=True)
    ThreadingHTTPServer(("", 8880), Handler).serve_forever()
