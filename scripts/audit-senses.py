#!/usr/bin/env python3
"""词库中文释义与例句语义一致性审计脚本。"""
import json
from pathlib import Path
import re

ROOT = Path(__file__).resolve().parent.parent
core = json.loads((ROOT / "backend" / "deck" / "core.json").read_text("utf-8"))
learning = json.loads((ROOT / "backend" / "deck" / "learning.json").read_text("utf-8"))

POS_PREFIX_RE = re.compile(r"^([a-z]+(?:\.[a-z]+)?\.)\s*(.*)$")
PAREN_RE = re.compile(r"[（(][^）)]*[）)]")
SPLIT_RE = re.compile(r"[、，,；;\s]+")


def extract_terms(zh_list, limit=None):
    out = []
    for line in zh_list:
        body = PAREN_RE.sub("", POS_PREFIX_RE.sub(r"\2", line))
        for seg in SPLIT_RE.split(body):
            t = re.sub(r"^[使很被把给向]", "", seg.strip())
            t = re.sub(r"[的地得着了过]$", "", t).strip()
            if t:
                out.append(t)
    return out[:limit] if limit is not None else out


def hit_ex(terms, ex_zh):
    for t in terms:
        if len(t) >= 2 and t in ex_zh:
            return True
        if len(t) >= 3:
            for i in range(len(t) - 1):
                if t[i : i + 2] in ex_zh:
                    return True
        if len(t) == 1 and t in ex_zh:
            return True
    return False


def stats(label, words):
    with_ex = hit_top2 = hit_primary = empty_zh = 0
    for w in words:
        if not w.get("zh"):
            empty_zh += 1
        if not w.get("ex"):
            continue
        with_ex += 1
        ex0 = w["ex"][0]["zh"]
        if hit_ex(extract_terms(w["zh"], 2), ex0):
            hit_top2 += 1
        if hit_ex(extract_terms([w["zh"][0]]), ex0):
            hit_primary += 1
    print(
        f"{label}: 共 {len(words)} 词（空释义 {empty_zh}），"
        f"首条例句命中前2义项 {hit_top2}/{with_ex} ({hit_top2/max(1,with_ex)*100:.1f}%)，"
        f"命中首词性 {hit_primary}/{with_ex} ({hit_primary/max(1,with_ex)*100:.1f}%)"
    )


stats("core.json", core["words"])
stats("learning.words", learning["words"])

by_w = {w["w"]: w for w in core["words"]}
samples = [
    "super", "suit", "natural", "still", "well", "will", "can", "fine",
    "mean", "like", "good", "watch", "kind", "fair", "cool", "basic",
    "sharp", "must", "may", "might", "give", "start", "leave", "along",
]
print("\n关键样本核验：")
for k in samples:
    w = by_w.get(k)
    if not w:
        continue
    ex0 = w["ex"][0] if w["ex"] else {"en": "", "zh": ""}
    print(f"  {k:<10} zh={w['zh']} | ex[0]={ex0['en']} ({ex0['zh']})")
