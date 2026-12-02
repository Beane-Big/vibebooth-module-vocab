#!/usr/bin/env python3
"""离线批量生成 vocab 中文高质量音频包（单文件只读 SQLite：dist/zh-audio.db）。

词库 backend/deck/core.json 内置只读，中文文本集合固定（约 1.24 万条、15.9 万字）。
本脚本在带 CUDA GPU 的机器上使用 Apache 2.0 开源大模型 Qwen3-TTS 一次性批量合成，
经静音裁剪、响度归一化并编码为单声道 24kHz 96 kbps MP3 后写入单文件 SQLite，
供后端直出、零运行时 CPU 推理开销。

常用命令：
  1) 查看词库中文统计（无需 GPU）：
     python scripts/build-zh-audio.py --stats

  2) 试听对比音色（先跑十几条典型句子到 dist/zh-audio-samples/，满意后再跑全量）：
     python scripts/build-zh-audio.py --sample --sample-speakers Serena,Vivian

  3) 全量生成（支持断点续传，随时 Ctrl+C 后重跑自动跳过已完成条目）：
     python scripts/build-zh-audio.py --speaker Serena --batch-size 8

  4) 若需重跑某几条（例如修正异常条目或听感微调）：
     python scripts/build-zh-audio.py --speaker Serena --regen-file dist/zh-audio-anomalies.tsv

  5) 验收音频包覆盖率、MP3 完整性与 SHA256（无需 GPU）：
     python scripts/build-zh-audio.py --verify
"""
from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_DECK = ROOT / "backend" / "deck" / "core.json"
DEFAULT_OUT = ROOT / "dist" / "zh-audio.db"
DEFAULT_SAMPLES = ROOT / "dist" / "zh-audio-samples"
DEFAULT_ANOMALIES = ROOT / "dist" / "zh-audio-anomalies.tsv"
DEFAULT_MODEL = "Qwen/Qwen3-TTS-12Hz-1.7B-CustomVoice"

# 与 backend/tts.go 的 posRe / plainZhAll 保持逐字一致。
POS_RE = re.compile(r"^[a-z]+\.\s*")
CJK_RE = re.compile(r"[\u3400-\u9fff]")
LATIN_WORD_RE = re.compile(r"[A-Za-z]+(?:['’-][A-Za-z]+)*")
DIGIT_RE = re.compile(r"\d")


def plain_zh_all(items: list[str]) -> str:
    parts = []
    for item in items:
        s = POS_RE.sub("", item).strip()
        if s:
            parts.append(s)
    return "；".join(parts)


def text_hash(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def extract_zh_texts(deck_path: Path) -> tuple[list[str], dict[str, int]]:
    """按与 backend/tts.go 完全一致的规则提取全部去重中文文本。"""
    with deck_path.open("r", encoding="utf-8") as f:
        data = json.load(f)
    words = data if isinstance(data, list) else data.get("words", [])

    seen: set[str] = set()
    ordered: list[str] = []
    def_count = 0
    sent_count = 0
    mixed_count = 0

    def add(s: str, is_def: bool) -> None:
        nonlocal def_count, sent_count, mixed_count
        s = s.strip()
        if not s or s in seen:
            return
        seen.add(s)
        ordered.append(s)
        if is_def:
            def_count += 1
        else:
            sent_count += 1
        if LATIN_WORD_RE.search(s):
            mixed_count += 1

    for w in words:
        zh_list = w.get("zh") or []
        if isinstance(zh_list, str):
            zh_list = [zh_list]
        d = plain_zh_all(zh_list)
        if d:
            add(d, is_def=True)
        for ex in w.get("ex") or []:
            z = (ex.get("zh") or "").strip()
            if z:
                add(z, is_def=False)

    stats = {
        "words": len(words),
        "unique_total": len(ordered),
        "unique_defs": def_count,
        "unique_sents": sent_count,
        "unique_mixed": mixed_count,
        "total_chars": sum(len(t) for t in ordered),
    }
    return ordered, stats


def pick_sample_texts(all_texts: list[str]) -> list[str]:
    """从词库挑出一组覆盖短释义、长多义项、高频多音字、中英混排的试听样本。"""
    text_set = set(all_texts)
    preferred = [
        "包括、包含、由…组成",
        "目的、目标；意图",
        "您有 Mac 或 PC 吗？",
        "CEO对结果非常满意。",
        "水的化学式为H-O-H。",
        "柳丁含有大量的维生素 C。",
        "A和B的区别是什么呢？",
    ]
    picked: list[str] = [t for t in preferred if t in text_set]

    def pick_first(pred, limit: int = 2) -> None:
        n = 0
        for t in all_texts:
            if t not in picked and pred(t):
                picked.append(t)
                n += 1
                if n >= limit:
                    break

    # 高频多音字测试
    for kw in ("目的地", "能干", "盲目的", "处理", "银行"):
        pick_first(lambda t, k=kw: k in t, limit=1)
    # 极短释义
    pick_first(lambda t: 2 <= len(t) <= 4 and "；" not in t and not LATIN_WORD_RE.search(t), limit=2)
    # 较长多义项释义（带分号）
    pick_first(lambda t: "；" in t and len(t) >= 18, limit=2)
    # 普通完整中文长例句
    pick_first(lambda t: t.endswith("。") and len(t) >= 22 and not LATIN_WORD_RE.search(t), limit=2)
    return picked[:16]


def init_db(db_path: Path) -> sqlite3.Connection:
    db_path.parent.mkdir(parents=True, exist_ok=True)
    conn = sqlite3.connect(str(db_path))
    conn.execute("PRAGMA journal_mode=WAL")
    conn.execute("PRAGMA synchronous=NORMAL")
    conn.execute(
        """
        CREATE TABLE IF NOT EXISTS meta (
            key TEXT PRIMARY KEY,
            value TEXT NOT NULL
        )
        """
    )
    conn.execute(
        """
        CREATE TABLE IF NOT EXISTS audio (
            hash TEXT PRIMARY KEY,
            text TEXT NOT NULL,
            mp3 BLOB NOT NULL,
            duration_ms INTEGER NOT NULL
        )
        """
    )
    conn.commit()
    return conn


def prune_stale(conn: sqlite3.Connection, valid_hashes: set[str]) -> int:
    existing = [row[0] for row in conn.execute("SELECT hash FROM audio").fetchall()]
    stale = [(h,) for h in existing if h not in valid_hashes]
    if stale:
        conn.executemany("DELETE FROM audio WHERE hash = ?", stale)
        conn.commit()
    return len(stale)


def finalize_db(conn: sqlite3.Connection, meta: dict[str, str]) -> None:
    for k, v in meta.items():
        conn.execute("INSERT OR REPLACE INTO meta(key, value) VALUES (?, ?)", (k, str(v)))
    conn.commit()
    conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
    conn.execute("PRAGMA journal_mode=DELETE")
    conn.execute("VACUUM")
    conn.commit()


def is_valid_mp3(data: bytes) -> bool:
    if len(data) < 64:
        return False
    if data[:3] == b"ID3":
        return True
    # MPEG 1/2/2.5 Layer III sync word: 11 leading 1-bits (0xFF, top 3 bits 0xE0)
    return data[0] == 0xFF and (data[1] & 0xE0) == 0xE0


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def verify_pack(deck_path: Path, db_path: Path) -> int:
    if not db_path.exists():
        print(f"错误：找不到音频包 {db_path}", file=sys.stderr)
        return 1
    all_texts, stats = extract_zh_texts(deck_path)
    expected = {text_hash(t): t for t in all_texts}

    conn = sqlite3.connect(f"{db_path.resolve().as_uri()}?mode=ro", uri=True)
    try:
        meta = dict(conn.execute("SELECT key, value FROM meta").fetchall())
        rows = conn.execute("SELECT hash, text, mp3, duration_ms FROM audio").fetchall()
    finally:
        conn.close()

    present: set[str] = set()
    corrupt: list[str] = []
    total_ms = 0
    for h, txt, blob, dur in rows:
        present.add(h)
        total_ms += int(dur)
        if text_hash(txt) != h or not is_valid_mp3(blob) or dur <= 0:
            corrupt.append(f"{h[:12]} {txt}")

    missing = [t for h, t in expected.items() if h not in present]
    extra = len(present - set(expected.keys()))
    size_mb = db_path.stat().st_size / (1024 * 1024)
    digest = sha256_file(db_path)

    print(f"音频包：{db_path}")
    print(f"大小：{size_mb:.2f} MB ({db_path.stat().st_size} bytes)")
    print(f"SHA256：{digest}")
    print(f"元信息：{json.dumps(meta, ensure_ascii=False)}")
    print(f"词库应有：{stats['unique_total']} 条 | 包内实有：{len(rows)} 条 | 缺失：{len(missing)} 条 | 多余：{extra} 条 | 损坏：{len(corrupt)} 条")
    print(f"总时长：{total_ms / 3600000:.2f} 小时（平均 {total_ms / max(len(rows), 1) / 1000:.2f} 秒/条）")

    if missing:
        print("缺失前 10 条：", file=sys.stderr)
        for t in missing[:10]:
            print(f"  - {t}", file=sys.stderr)
    if corrupt:
        print("损坏前 10 条：", file=sys.stderr)
        for c in corrupt[:10]:
            print(f"  - {c}", file=sys.stderr)
    if missing or corrupt:
        return 1
    print("校验通过：100% 覆盖词库且全部 MP3 完整有效。")
    return 0


# ---- 以下音频处理与 GPU 推理逻辑按需导入 numpy / torch / qwen_tts ----


def safe_trim(samples, rate: int, head_ms: int = 35, tail_ms: int = 80, db_floor: float = 48.0):
    import numpy as np

    audio = np.asarray(samples, dtype=np.float32)
    if audio.ndim > 1:
        audio = np.mean(audio, axis=-1, dtype=np.float32)
    if len(audio) == 0:
        return audio
    frame = max(1, rate // 100)  # 10ms 帧
    n_frames = len(audio) // frame
    if n_frames == 0:
        return audio
    rms = np.sqrt(np.mean(audio[: n_frames * frame].reshape(n_frames, frame) ** 2, axis=1))
    peak = float(np.max(rms))
    if peak <= 1e-6:
        return audio
    threshold = max(1e-4, peak * (10.0 ** (-db_floor / 20.0)))
    active = np.flatnonzero(rms > threshold)
    if len(active) == 0:
        return audio
    head_pad = round(rate * head_ms / 1000)
    tail_pad = round(rate * tail_ms / 1000)
    start = max(0, int(active[0]) * frame - head_pad)
    end = min(len(audio), int(active[-1] + 1) * frame + tail_pad)
    return audio[start:end]


def normalize_loudness(samples, rate: int, target_dbfs: float = -18.5):
    """按活跃语音段 RMS 归一化并做软拐点限幅（-1.0 dBFS），与英文音色响度均衡。"""
    import numpy as np

    y = np.asarray(samples, dtype=np.float32)
    if len(y) == 0:
        return y, 0.0
    frame = max(1, rate // 100)
    n_frames = len(y) // frame
    active_rms = 0.0
    if n_frames > 0:
        frms = np.sqrt(np.mean(y[: n_frames * frame].reshape(n_frames, frame) ** 2, axis=1))
        peak_rms = float(np.max(frms))
        if peak_rms > 1e-6:
            active = frms[frms > max(1e-4, peak_rms * (10.0 ** (-30.0 / 20.0)))]
            active_rms = float(np.sqrt(np.mean(active**2))) if len(active) else peak_rms
            target_rms = 10.0 ** (target_dbfs / 20.0)
            scale = min(3.5, target_rms / max(active_rms, 1e-6))
            y = y * scale
    ceiling = 0.891  # -1.0 dBFS
    knee = 0.75
    abs_y = np.abs(y)
    over = abs_y > knee
    if np.any(over):
        excess = abs_y[over] - knee
        span = ceiling - knee
        y[over] = np.sign(y[over]) * (knee + span * np.tanh(excess / span))
    return np.clip(y, -ceiling, ceiling).astype(np.float32), active_rms


def encode_mp3(samples, rate: int, bitrate_kbps: int = 96, target_rate: int = 24000) -> bytes:
    """编码为单声道恒定码率 MP3：优先 ffmpeg libmp3lame（质量最高），缺 ffmpeg 时回退 soundfile。"""
    import numpy as np

    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg:
        pcm16 = np.clip(np.round(samples * 32767.0), -32768, 32767).astype("<i2").tobytes()
        cmd = [
            ffmpeg,
            "-hide_banner",
            "-loglevel",
            "error",
            "-f",
            "s16le",
            "-ar",
            str(rate),
            "-ac",
            "1",
            "-i",
            "pipe:0",
            "-ar",
            str(target_rate),
            "-ac",
            "1",
            "-c:a",
            "libmp3lame",
            "-b:a",
            f"{bitrate_kbps}k",
            "-q:a",
            "0",
            "-f",
            "mp3",
            "pipe:1",
        ]
        res = subprocess.run(cmd, input=pcm16, capture_output=True, check=True)
        return res.stdout

    import soundfile as sf

    buf = io.BytesIO()
    sf.write(buf, samples, rate, format="MP3", bitrate_mode="CONSTANT", compression_level=0.2)
    return buf.getvalue()


def qa_check(text: str, duration_ms: int, raw_active_rms: float) -> str | None:
    """检测自回归大模型偶发的吞字（过短/静音）或重复拖尾（过长）异常。"""
    if raw_active_rms < 0.004:
        return f"near_silence(rms={raw_active_rms:.5f})"
    cjk = len(CJK_RE.findall(text))
    latin_words = len(LATIN_WORD_RE.findall(text))
    digits = len(DIGIT_RE.findall(text))
    units = max(1.0, cjk + 1.5 * latin_words + 1.0 * digits)
    # 单音节词至少 260ms；正常语速约 200~330ms/字，留出充分停顿容差避免误杀正常句。
    min_ms = max(240, int(units * 90))
    max_ms = max(3800, int(units * 560 + 2000))
    if duration_ms < min_ms:
        return f"too_short({duration_ms}ms<{min_ms}ms,units={units:.1f})"
    if duration_ms > max_ms:
        return f"too_long({duration_ms}ms>{max_ms}ms,units={units:.1f})"
    return None


def load_qwen3_tts(model_id: str, device: str):
    import torch
    import transformers
    from qwen_tts import Qwen3TTSModel

    transformers.logging.set_verbosity_error()

    if device.startswith("cuda") and not torch.cuda.is_available():
        raise SystemExit("未检测到可用的 CUDA GPU。请在带 NVIDIA GPU 的机器上运行，或显式传入 --device。")

    if device.startswith("cuda"):
        torch.backends.cuda.matmul.allow_tf32 = True
        torch.backends.cudnn.allow_tf32 = True
        torch.set_float32_matmul_precision("high")

    if device.startswith("cuda") and torch.cuda.is_bf16_supported():
        dtype = torch.bfloat16
    elif device.startswith("cuda"):
        dtype = torch.float16
    else:
        dtype = torch.float32

    kwargs: dict = {"device_map": device, "dtype": dtype}
    try:
        import flash_attn  # noqa: F401

        if device.startswith("cuda"):
            kwargs["attn_implementation"] = "flash_attention_2"
    except ImportError:
        if device.startswith("cuda"):
            kwargs["attn_implementation"] = "sdpa"

    print(f"加载模型 {model_id} (device={device}, dtype={dtype}, attn={kwargs.get('attn_implementation', 'default')})…", flush=True)
    model = Qwen3TTSModel.from_pretrained(model_id, **kwargs)

    # 声码器 speech_tokenizer.decode 一次性把整个 batch 拼成大张量做 Conv1d 上采样，长句在 8GB 显卡上极易 OOM；
    # 改为逐条解码（耗时几乎为 0，且消除 batch 内 padding），可省下 2~3 GB 峰值显存，让大 batch 稳定跑到最后。
    tok = getattr(getattr(model, "model", None), "speech_tokenizer", None)
    if tok is not None and hasattr(tok, "decode"):
        orig_decode = tok.decode

        def _decode_one_by_one(inputs, *a, **kw):
            if isinstance(inputs, (list, tuple)) and len(inputs) > 1:
                all_wavs = []
                fs = 24000
                for item in inputs:
                    w, fs = orig_decode([item], *a, **kw)
                    all_wavs.extend(w)
                return all_wavs, fs
            return orig_decode(inputs, *a, **kw)

        tok.decode = _decode_one_by_one

    return model


def synth_batch(
    model,
    texts: list[str],
    speaker: str,
    instruct: str,
    seed: int | None = None,
    temperature: float = 0.45,
    top_p: float = 0.85,
    subtalker_temperature: float = 0.55,
    repetition_penalty: float = 1.05,
):
    import numpy as np
    import torch

    if seed is not None:
        torch.manual_seed(seed)
        if torch.cuda.is_available():
            torch.cuda.manual_seed_all(seed)

    n = len(texts)
    max_len = max(len(t) for t in texts)
    # 12.5 Hz tokenizer：1 个汉字约 0.28s ≈ 3.5 tokens；留足 3 倍余量，同时防止偶发不吐 EOS 拖死整批与拉爆显存。
    max_new_tokens = min(768, max(72, int(max_len * 9 + 36)))

    call_kwargs = {
        "text": texts,
        "language": ["Chinese"] * n,
        "speaker": [speaker] * n,
        "max_new_tokens": max_new_tokens,
        "temperature": temperature,
        "top_p": top_p,
        "subtalker_temperature": subtalker_temperature,
        "repetition_penalty": repetition_penalty,
    }
    if instruct:
        call_kwargs["instruct"] = [instruct] * n

    with torch.inference_mode():
        wavs, sr = model.generate_custom_voice(**call_kwargs)
    cpu_wavs = [np.asarray(w, dtype=np.float32) for w in wavs]
    del wavs
    return cpu_wavs, int(sr)


def process_waveform(wav, sr: int, text: str, bitrate: int) -> tuple[bytes, int, str | None]:
    trimmed = safe_trim(wav, sr)
    if len(trimmed) == 0:
        return b"", 0, "empty_audio"
    normed, raw_rms = normalize_loudness(trimmed, sr)
    duration_ms = int(round(len(normed) * 1000.0 / sr))
    issue = qa_check(text, duration_ms, raw_rms)
    mp3 = encode_mp3(normed, sr, bitrate_kbps=bitrate)
    return mp3, duration_ms, issue


def run_samples(args: argparse.Namespace, all_texts: list[str]) -> int:
    samples = pick_sample_texts(all_texts)
    speakers = [s.strip() for s in args.sample_speakers.split(",") if s.strip()]
    model = load_qwen3_tts(args.model, args.device)
    out_root = Path(args.sample_dir)
    out_root.mkdir(parents=True, exist_ok=True)

    for spk in speakers:
        spk_dir = out_root / spk
        spk_dir.mkdir(parents=True, exist_ok=True)
        print(
            f"\n生成试听样本：{spk}（temp={args.temperature}, top_p={args.top_p}, sub_temp={args.subtalker_temperature}, instruct={args.instruct!r}）→ {spk_dir}",
            flush=True,
        )
        for idx, text in enumerate(samples, 1):
            wavs, sr = synth_batch(
                model,
                [text],
                spk,
                args.instruct,
                seed=args.seed + idx,
                temperature=args.temperature,
                top_p=args.top_p,
                subtalker_temperature=args.subtalker_temperature,
                repetition_penalty=args.repetition_penalty,
            )
            mp3, dur_ms, issue = process_waveform(wavs[0], sr, text, args.bitrate)
            slug = re.sub(r"[^\w\u4e00-\u9fff]+", "_", text)[:24].strip("_") or f"item_{idx}"
            fname = spk_dir / f"{idx:02d}_{slug}.mp3"
            fname.write_bytes(mp3)
            flag = f" [QA:{issue}]" if issue else ""
            print(f"  [{idx:02d}/{len(samples)}] {dur_ms / 1000:.2f}s {len(mp3) / 1024:.1f}KB  {text}{flag}", flush=True)

    print(f"\n试听样本已生成到：{out_root}，请试听挑好音色后再执行全量生成。")
    return 0


def load_regen_texts(args: argparse.Namespace, valid_set: set[str]) -> list[str]:
    targets: list[str] = []
    if args.regen_text:
        for t in args.regen_text:
            t = t.strip()
            if t:
                targets.append(t)
    if args.regen_file:
        p = Path(args.regen_file)
        with p.open("r", encoding="utf-8") as f:
            for line in f:
                s = line.strip()
                if not s or s.startswith("#") or s.startswith("hash\t"):
                    continue
                # 支持 anomalies.tsv（hash\tissue\ttext）或每行一条纯文本
                parts = s.split("\t")
                txt = parts[-1].strip()
                if txt:
                    targets.append(txt)
    unknown = [t for t in targets if t not in valid_set]
    if unknown:
        print(f"警告：以下 {len(unknown)} 条不在当前 core.json 中，已忽略：{unknown[:5]}", file=sys.stderr)
    seen: set[str] = set()
    res = []
    for t in targets:
        if t in valid_set and t not in seen:
            seen.add(t)
            res.append(t)
    return res


def run_build(args: argparse.Namespace, all_texts: list[str]) -> int:
    if not shutil.which("ffmpeg"):
        print("提示：未检测到 ffmpeg，将回退使用 soundfile 编码 MP3（建议安装 ffmpeg 以获得精确 96kbps LAME 最佳音质）。", file=sys.stderr)

    db_path = Path(args.output)
    conn = init_db(db_path)
    valid_set = set(all_texts)

    regen_mode = bool(args.regen_text or args.regen_file)
    if regen_mode:
        todo = load_regen_texts(args, valid_set)
        print(f"定向重生成模式：共 {len(todo)} 条", flush=True)
    else:
        existing = {row[0] for row in conn.execute("SELECT hash FROM audio").fetchall()}
        todo = [t for t in all_texts if text_hash(t) not in existing]
        print(f"词库共 {len(all_texts)} 条，已完成 {len(existing)} 条，本次待生成 {len(todo)} 条", flush=True)

    if not todo:
        if args.prune:
            removed = prune_stale(conn, {text_hash(t) for t in all_texts})
            if removed:
                print(f"已清理 {removed} 条词库中不再使用的旧音频。")
        print("全部条目已生成，执行收尾压缩与校验…")
        finalize_db(
            conn,
            {
                "schema": "1",
                "model": args.model,
                "speaker": args.speaker,
                "instruct": args.instruct,
                "bitrate_kbps": str(args.bitrate),
                "updated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            },
        )
        conn.close()
        return verify_pack(Path(args.deck), db_path)

    # 按字符长度排序分桶，减少 batch padding 浪费，显著提升 GPU 吞吐。
    todo.sort(key=len)

    model = load_qwen3_tts(args.model, args.device)
    import concurrent.futures
    import torch

    try:
        from tqdm import tqdm
    except ImportError:
        tqdm = None

    anomalies: list[tuple[str, str, str]] = []
    retries_total = 0
    t_start = time.monotonic()
    done = 0
    batch_idx = 0
    bs = max(1, args.batch_size)
    is_cuda = args.device.startswith("cuda") and torch.cuda.is_available()
    vram_guard_bytes = int(args.empty_cache_gb * (1024**3))
    pbar = tqdm(total=len(todo), unit="句", dynamic_ncols=True) if tqdm else None

    with concurrent.futures.ThreadPoolExecutor(max_workers=min(4, os.cpu_count() or 2)) as pool:
        try:
            for offset in range(0, len(todo), bs):
                batch_idx += 1
                batch = todo[offset : offset + bs]
                gen_opts = {
                    "temperature": args.temperature,
                    "top_p": args.top_p,
                    "subtalker_temperature": args.subtalker_temperature,
                    "repetition_penalty": args.repetition_penalty,
                }
                try:
                    wavs, sr = synth_batch(model, batch, args.speaker, args.instruct, seed=args.seed + offset, **gen_opts)
                except RuntimeError as e:
                    # 若整批 OOM 或异常，安全清理显存后降级逐条合成，避免中断大任务。
                    if is_cuda:
                        try:
                            torch.cuda.empty_cache()
                        except Exception:
                            pass
                    print(f"\n批次 {offset} 推理异常（{e}），降级逐条重试…", file=sys.stderr, flush=True)
                    wavs = []
                    sr = 24000
                    for j, item in enumerate(batch):
                        w1, sr = synth_batch(model, [item], args.speaker, args.instruct, seed=args.seed + offset + j, **gen_opts)
                        wavs.append(w1[0])

                # 防止 Windows WDDM 显存碎片累积顶满 8GB 后悄悄溢出到系统共享内存（会导致速度暴跌 5~10 倍）。
                if is_cuda and (batch_idx % 4 == 0 or torch.cuda.memory_reserved() >= vram_guard_bytes):
                    torch.cuda.empty_cache()

                # 多线程并行做响度归一化与 ffmpeg MP3 编码，缩短 CPU 等待。
                processed = list(pool.map(lambda pair: process_waveform(pair[0], sr, pair[1], args.bitrate), zip(wavs, batch)))

                rows_to_write: list[tuple[str, str, bytes, int]] = []
                for j, text in enumerate(batch):
                    h = text_hash(text)
                    mp3, dur_ms, issue = processed[j]

                    # QA 异常自动单条换 seed 重试
                    attempt = 0
                    while issue and attempt < args.retries:
                        attempt += 1
                        retries_total += 1
                        retry_seed = args.seed + offset * 17 + j * 31 + attempt * 1009
                        w_retry, sr_retry = synth_batch(model, [text], args.speaker, args.instruct, seed=retry_seed, **gen_opts)
                        mp3_r, dur_r, issue_r = process_waveform(w_retry[0], sr_retry, text, args.bitrate)
                        if not issue_r or (len(mp3_r) > 0 and len(mp3) == 0):
                            mp3, dur_ms, issue = mp3_r, dur_r, issue_r
                        if not issue:
                            break

                    if issue:
                        anomalies.append((h, issue, text))
                    if mp3:
                        rows_to_write.append((h, text, mp3, dur_ms))

                conn.executemany(
                    "INSERT OR REPLACE INTO audio(hash, text, mp3, duration_ms) VALUES (?, ?, ?, ?)",
                    rows_to_write,
                )
                conn.commit()
                done += len(batch)
                if pbar is not None:
                    pbar.update(len(batch))
                    if is_cuda:
                        vram_gb = torch.cuda.memory_reserved() / (1024**3)
                        pbar.set_postfix(vram=f"{vram_gb:.1f}G", retry=retries_total, anom=len(anomalies), refresh=False)
                elif done % max(bs * 10, 50) == 0 or done == len(todo):
                    dt = time.monotonic() - t_start
                    speed = done / max(dt, 1e-3)
                    eta = (len(todo) - done) / max(speed, 1e-3)
                    print(f"进度：{done}/{len(todo)} ({done * 100 / len(todo):.1f}%) | {speed:.2f} 句/秒 | 剩余约 {eta / 60:.1f} 分钟 | 重试 {retries_total} | 异常 {len(anomalies)}", flush=True)
        finally:
            if pbar is not None:
                pbar.close()

    if anomalies:
        anom_path = Path(args.anomalies)
        anom_path.parent.mkdir(parents=True, exist_ok=True)
        with anom_path.open("w", encoding="utf-8") as f:
            f.write("hash\tissue\ttext\n")
            for h, issue, text in anomalies:
                f.write(f"{h}\t{issue}\t{text}\n")
        print(f"\n注意：有 {len(anomalies)} 条在重试后仍触发 QA 提示，已写入 {anom_path}，可抽听后用 --regen-file 重跑。")

    if args.prune:
        removed = prune_stale(conn, {text_hash(t) for t in all_texts})
        if removed:
            print(f"已清理 {removed} 条词库中不再使用的旧音频。")

    finalize_db(
        conn,
        {
            "schema": "1",
            "model": args.model,
            "speaker": args.speaker,
            "instruct": args.instruct,
            "temperature": str(args.temperature),
            "top_p": str(args.top_p),
            "subtalker_temperature": str(args.subtalker_temperature),
            "bitrate_kbps": str(args.bitrate),
            "updated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        },
    )
    conn.close()
    print(f"\n全部完成，耗时 {(time.monotonic() - t_start) / 60:.1f} 分钟。")
    return verify_pack(Path(args.deck), db_path)


def main() -> int:
    for stream in (sys.stdout, sys.stderr):
        if hasattr(stream, "reconfigure"):
            try:
                stream.reconfigure(encoding="utf-8", errors="replace")
            except Exception:
                pass
    p = argparse.ArgumentParser(description="批量离线生成 vocab 中文高质量音频包（zh-audio.db）")
    p.add_argument("--deck", default=str(DEFAULT_DECK), help="词库 JSON 路径（默认 backend/deck/core.json）")
    p.add_argument("--output", "-o", default=str(DEFAULT_OUT), help="输出 SQLite 路径（默认 dist/zh-audio.db）")
    p.add_argument("--model", default=DEFAULT_MODEL, help="HuggingFace 模型 ID 或本地下载目录")
    p.add_argument("--speaker", default="Serena", help="Qwen3-TTS CustomVoice 说话人（推荐 Serena 或 Vivian）")
    p.add_argument(
        "--instruct",
        default="用平静客观的语气正常说话，不要带多余感情",
        help="风格指令（默认平静客观；传空串 \"\" 则完全不传指令）",
    )
    p.add_argument("--temperature", type=float, default=0.45, help="采样温度，越低语气越平实稳定（模型原生默认 0.9，词典朗读建议 0.35~0.55）")
    p.add_argument("--top-p", type=float, default=0.85, help="核采样 top_p（默认 0.85）")
    p.add_argument("--subtalker-temperature", type=float, default=0.55, help="声学细节采样温度（默认 0.55，降低戏剧化起伏）")
    p.add_argument("--repetition-penalty", type=float, default=1.05, help="重复惩罚（默认 1.05）")
    p.add_argument("--device", default="cuda:0", help="推理设备（默认 cuda:0）")
    p.add_argument("--batch-size", type=int, default=8, help="批大小（16GB 显存建议 8~16，8GB 建议 2）")
    p.add_argument("--empty-cache-gb", type=float, default=6.0, help="CUDA 预留显存达到该阈值（GB）时自动清理碎片，防 Windows 溢出到共享内存")
    p.add_argument("--bitrate", type=int, default=96, help="MP3 恒定码率 kbps（默认 96）")
    p.add_argument("--retries", type=int, default=3, help="QA 异常时的最大单条重试次数")
    p.add_argument("--seed", type=int, default=2026, help="基础随机种子")
    p.add_argument("--stats", action="store_true", help="仅打印词库中文统计（无需 GPU）")
    p.add_argument("--sample", action="store_true", help="仅生成十几条典型试听样本 MP3")
    p.add_argument("--sample-speakers", default="Serena,Vivian", help="--sample 模式下对比的说话人列表")
    p.add_argument("--sample-dir", default=str(DEFAULT_SAMPLES), help="--sample 输出目录")
    p.add_argument("--regen-text", action="append", help="定向重新生成指定文本并覆盖进音频包（可重复传入）")
    p.add_argument("--regen-file", help="定向重新生成文件里的文本（支持 anomalies.tsv 或纯文本逐行）")
    p.add_argument("--anomalies", default=str(DEFAULT_ANOMALIES), help="QA 异常清单输出路径")
    p.add_argument("--prune", action="store_true", help="收尾时清理包内不再存在于当前 core.json 的旧音频并 VACUUM 压缩")
    p.add_argument("--verify", action="store_true", help="校验音频包覆盖率、完整性并打印 SHA256（无需 GPU）")
    args = p.parse_args()

    deck_path = Path(args.deck)
    if args.verify:
        return verify_pack(deck_path, Path(args.output))

    all_texts, stats = extract_zh_texts(deck_path)
    if args.stats:
        print(json.dumps(stats, ensure_ascii=False, indent=2))
        return 0
    if args.sample:
        return run_samples(args, all_texts)
    return run_build(args, all_texts)


if __name__ == "__main__":
    raise SystemExit(main())
