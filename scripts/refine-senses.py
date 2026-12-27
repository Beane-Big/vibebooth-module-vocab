#!/usr/bin/env python3
"""全量词库中文释义排序、清洗与例句语义对齐脚本（幂等）。

覆盖范围：
  - backend/deck/core.json（核心 2598 词，供视频与核心学习）
  - backend/deck/learning.json（8591 扩展词 + patches + dict）
  - backend/deck/dict.json（核心查词词典）
约束：
  - 不改动词头 w、序号 n、词频 f、音标 us/uk、词形 forms 与例句条数 len(ex)
  - 保留 deck/learning-core-curated.json 中人工恢复的核心词条不动
"""
import json
from pathlib import Path
import re

ROOT = Path(__file__).resolve().parent.parent
CORE_FILE = ROOT / "backend" / "deck" / "core.json"
LEARNING_FILE = ROOT / "backend" / "deck" / "learning.json"
LEARNING_EX_FILE = ROOT / "backend" / "deck" / "learning-examples.json"
DICT_FILE = ROOT / "backend" / "deck" / "dict.json"
OVERRIDES_FILE = ROOT / "deck" / "zh-overrides.json"
CURATED_FILE = ROOT / "deck" / "learning-core-curated.json"

TYPO_FIXES = [
    (re.compile(r"守侯"), "守候"),
    (re.compile(r"帐簿"), "账簿"),
    (re.compile(r"意谓"), "意思是"),
]

OBSCURE_SENSE_RE = re.compile(
    r"(跑龙套|冗员|特级品|未发酵葡萄汁|半升音调|蒸馏室|白痴|碱性的|嫡亲|同胞的|"
    r"找头|屑片|要隘|剧照|专车|号外|生叶|把持力|惊起|礼仪用的|卸任|陆军少校|瘦狗类|顺串|泻肚子)"
)

DICT_OVERRIDES = {
    "aids": [
        "n. 帮助、援助、辅助工具（aid的复数）",
        "v. 帮助、援助（aid的第三人称单数）",
        "n. 艾滋病（大写 AIDS）",
    ],
}

DICT_INFLECTED_KEEP = {
    "gps", "carlos", "charles", "jonas", "initials", "abbreviations", "callas", "legumes",
}

DICT_POLLUTION_RE = re.compile(
    r"(爱滋病|艾滋病|（姓氏）|（人名）|（男子名）|（女子名）|（篮球队名）|（地名）|（尼日利亚州名）|的缩写|缩写)"
)

POS_PREFIX_RE = re.compile(r"^([a-z]+(?:\.[a-z]+)?\.)\s*(.*)$")
PAREN_RE = re.compile(r"[（(][^）)]*[）)]")
SPLIT_RE = re.compile(r"[、，,；;]+")
EN_TOKEN_RE = re.compile(r"[a-z]+(?:['’-][a-z]+)*")

DET_BEFORE_NOUN = {
    "a", "an", "the", "this", "that", "these", "those",
    "my", "your", "his", "her", "its", "our", "their",
    "some", "any", "every", "each", "no", "one", "two", "three", "many", "several", "much",
}
AUX_BEFORE_VERB = {
    "to", "will", "would", "can", "could", "shall", "should", "may", "might", "must",
    "do", "does", "did", "don't", "doesn't", "didn't", "won't", "can't", "couldn't", "shouldn't", "wouldn't",
    "please", "let's",
}
SUBJ_PRON = {"i", "you", "he", "she", "we", "they"}
ADV_BEFORE_ADJ = {
    "very", "so", "too", "quite", "rather", "really", "extremely", "super", "pretty", "most", "more", "less", "how",
}
COPULA = {
    "is", "am", "are", "was", "were", "be", "been", "being",
    "feel", "feels", "felt", "look", "looks", "looked", "seem", "seems", "seemed",
    "become", "becomes", "became", "sound", "sounds", "taste", "tastes", "smell", "smells",
    "remain", "remains", "stay", "stays",
}
PREP_SET = {
    "in", "on", "at", "of", "for", "with", "by", "from", "into", "about",
    "after", "before", "under", "over", "between", "through", "without", "during",
}
MODALS = {"can", "could", "will", "would", "shall", "should", "may", "might", "must"}


def parse_pos_line(line: str):
    m = POS_PREFIX_RE.match(line.strip())
    if not m:
        return "", line.strip()
    return m.group(1), m.group(2).strip()


def split_senses(body: str):
    return [s.strip() for s in SPLIT_RE.split(body) if s.strip()]


def clean_sense_text(s: str) -> str:
    out = s.strip()
    for pat, rep in TYPO_FIXES:
        out = pat.sub(rep, out)
    return out


def sense_core(sense: str) -> str:
    s = PAREN_RE.sub("", sense).strip()
    s = re.sub(r"^[使很被把给向]", "", s)
    s = re.sub(r"[的地得着了过]$", "", s)
    return s.strip()


def normalize_pos_group(pos: str) -> str:
    if pos in ("vt.", "vi.", "v."):
        return "v"
    if pos in ("a.", "adj."):
        return "a"
    if pos in ("adv.", "ad."):
        return "adv"
    if pos in ("n.", "pl."):
        return "n"
    if pos in ("aux.", "v.aux."):
        return "aux"
    if pos == "prep.":
        return "prep"
    if pos == "conj.":
        return "conj"
    if pos == "pron.":
        return "pron"
    if pos == "num.":
        return "num"
    if pos == "art.":
        return "art"
    return pos


def english_pos_cue(en: str, forms):
    tokens = EN_TOKEN_RE.findall(en.lower())
    form_set = {f.lower() for f in forms}
    base = forms[0].lower() if forms else ""
    scores = {"v": 0.0, "a": 0.0, "n": 0.0, "adv": 0.0, "prep": 0.0, "conj": 0.0, "aux": 0.0}

    for i, tok in enumerate(tokens):
        if tok not in form_set:
            continue
        prev = tokens[i - 1] if i > 0 else ""
        nxt = tokens[i + 1] if i + 1 < len(tokens) else ""

        if tok != base:
            if tok.endswith("ed") or tok.endswith("ing"):
                scores["v"] += 1.5
            elif tok.endswith("s") and prev not in DET_BEFORE_NOUN:
                scores["v"] += 0.5

        if prev in AUX_BEFORE_VERB:
            scores["v"] += 1.8
        if prev in SUBJ_PRON and tok not in COPULA:
            scores["v"] += 1.2
        if prev in ADV_BEFORE_ADJ:
            scores["a"] += 1.8
        if prev in COPULA:
            scores["a"] += 1.2
        if prev in DET_BEFORE_NOUN:
            if not nxt or nxt in PREP_SET or nxt in COPULA or nxt in AUX_BEFORE_VERB:
                scores["n"] += 1.6
            else:
                scores["n"] += 0.6
                scores["a"] += 0.6
        if prev in PREP_SET and (not nxt or nxt in PREP_SET):
            scores["n"] += 1.0

        if tok in MODALS and nxt and (nxt in ("not", "be", "have") or nxt not in DET_BEFORE_NOUN):
            scores["aux"] += 2.5

    return scores


def sense_match_score(sense: str, ex_zh: str) -> float:
    core = sense_core(sense)
    if not core:
        return 0.0
    if len(core) >= 2:
        if core in ex_zh:
            return 3.0
        if len(core) >= 3:
            for i in range(len(core) - 1):
                if core[i : i + 2] in ex_zh:
                    return 1.5
        if len(core) == 2 and core[0] in ex_zh and core[1] in ex_zh:
            return 0.6
    elif len(core) == 1 and core in ex_zh:
        return 1.0
    return 0.0


def morph_prior(word: str, pos_group: str) -> float:
    if word.endswith("ly") and len(word) > 4 and pos_group == "adv":
        return 0.8
    if re.search(r"(tion|sion|ment|ness|ity|ance|ence|ship|ism)$", word) and pos_group == "n":
        return 0.6
    if re.search(r"(ous|ful|less|able|ible|ive|ish)$", word) and pos_group == "a":
        return 0.6
    if re.search(r"(ize|ise|ify|ate)$", word) and pos_group == "v":
        return 0.4
    return 0.0


def refine_word(word_obj: dict, overrides: dict, curated_set: set, extra_examples=None):
    w = word_obj["w"]
    if w in curated_set:
        return False, False

    orig_zh = list(word_obj["zh"])
    orig_ex_order = [e["en"] for e in word_obj["ex"]]
    all_examples = list(word_obj["ex"]) + list(extra_examples or [])
    forms = word_obj.get("forms") or [w]

    if w in overrides:
        next_zh = list(overrides[w])
    else:
        parsed_lines = []
        for orig_idx, raw_line in enumerate(word_obj["zh"]):
            pos, body = parse_pos_line(raw_line)
            seen = set()
            raw_senses = []
            for s in split_senses(body):
                cs = clean_sense_text(s)
                if cs and cs not in seen:
                    seen.add(cs)
                    raw_senses.append(cs)

            scored_senses = []
            for s_idx, s in enumerate(raw_senses):
                hit = sum(sense_match_score(s, e["zh"]) for e in all_examples)
                pen = -4.0 if OBSCURE_SENSE_RE.search(s) else 0.0
                scored_senses.append((hit + pen, -s_idx, s))
            scored_senses.sort(reverse=True)
            ordered_senses = [x[2] for x in scored_senses]

            pos_group = normalize_pos_group(pos)
            zh_line_score = 0.0
            en_cue_score = 0.0
            for e in all_examples:
                best_hit = max((sense_match_score(s, e["zh"]) for s in ordered_senses), default=0.0)
                zh_line_score += best_hit
                en_cue_score += english_pos_cue(e["en"], forms).get(pos_group, 0.0)

            obscure_pen = -3.0 if (ordered_senses and OBSCURE_SENSE_RE.search(ordered_senses[0])) else 0.0
            total_score = zh_line_score * 1.4 + en_cue_score * 0.7 + morph_prior(w, pos_group) + obscure_pen
            text = f"{pos} {'、'.join(ordered_senses)}" if pos else "、".join(ordered_senses)
            parsed_lines.append({
                "orig_idx": orig_idx,
                "zh_line_score": zh_line_score,
                "total_score": total_score,
                "text": text,
            })

        if len(parsed_lines) > 1:
            first = parsed_lines[0]
            best_sorted = sorted(parsed_lines, key=lambda x: (-x["total_score"], x["orig_idx"]))
            if (
                best_sorted[0]["orig_idx"] != 0
                and first["zh_line_score"] > 0
                and (best_sorted[0]["total_score"] - first["total_score"]) < 1.5
            ):
                pass
            elif best_sorted[0]["orig_idx"] != 0 and (best_sorted[0]["total_score"] - first["total_score"]) >= 1.2:
                parsed_lines = best_sorted
        next_zh = [x["text"] for x in parsed_lines if x["text"]]

    if next_zh:
        word_obj["zh"] = next_zh

    # 按最终确定的 zh[0] 重排 word_obj["ex"]，确保 ex[0] 和 ex[1] 语义一致
    if len(word_obj["ex"]) > 1 and word_obj["zh"]:
        p_pos, p_body = parse_pos_line(word_obj["zh"][0])
        p_group = normalize_pos_group(p_pos)
        p_senses = split_senses(p_body)
        top2 = p_senses[:2]
        rest_p = p_senses[2:]
        sec_senses = []
        for line in word_obj["zh"][1:]:
            sec_senses.extend(split_senses(parse_pos_line(line)[1]))

        scored_ex = []
        for idx, e in enumerate(word_obj["ex"]):
            sc = 0.0
            hit_top2 = max((sense_match_score(s, e["zh"]) for s in top2), default=0.0)
            sc += hit_top2 * 4.0
            if hit_top2 == 0.0:
                hit_rest = max((sense_match_score(s, e["zh"]) for s in rest_p), default=0.0)
                sc += hit_rest * 2.0
            if sc == 0.0:
                hit_sec = max((sense_match_score(s, e["zh"]) for s in sec_senses), default=0.0)
                sc += hit_sec * 0.5
            sc += english_pos_cue(e["en"], forms).get(p_group, 0.0) * 1.5
            wc = len(re.findall(r"[a-zA-Z]+", e["en"]))
            if 5 <= wc <= 12:
                sc += 0.3
            scored_ex.append((sc, -idx, e))
        scored_ex.sort(reverse=True)
        word_obj["ex"] = [x[2] for x in scored_ex]

    return word_obj["zh"] != orig_zh, [e["en"] for e in word_obj["ex"]] != orig_ex_order


def main():
    overrides = json.loads(OVERRIDES_FILE.read_text("utf-8")) if OVERRIDES_FILE.exists() else {}
    curated = json.loads(CURATED_FILE.read_text("utf-8")) if CURATED_FILE.exists() else {}
    curated_set = set(curated.keys())

    core = json.loads(CORE_FILE.read_text("utf-8"))
    learning = json.loads(LEARNING_FILE.read_text("utf-8"))
    learning_ex = json.loads(LEARNING_EX_FILE.read_text("utf-8")) if LEARNING_EX_FILE.exists() else {}
    dict_data = json.loads(DICT_FILE.read_text("utf-8"))

    updated_zh = {}
    core_zh_chg = core_ex_chg = 0
    for w in core["words"]:
        cz, ce = refine_word(w, overrides, curated_set, learning_ex.get(w["w"]))
        core_zh_chg += int(cz)
        core_ex_chg += int(ce)
        updated_zh[w["w"]] = w["zh"]

    patch_zh_chg = patch_ex_chg = 0
    for key, pw in learning["patches"].items():
        if key in curated_set:
            continue
        cz, ce = refine_word(pw, overrides, curated_set, learning_ex.get(pw["w"]))
        patch_zh_chg += int(cz)
        patch_ex_chg += int(ce)
        updated_zh[pw["w"]] = pw["zh"]

    learn_zh_chg = learn_ex_chg = 0
    for w in learning["words"]:
        cz, ce = refine_word(w, overrides, curated_set, learning_ex.get(w["w"]))
        learn_zh_chg += int(cz)
        learn_ex_chg += int(ce)
        updated_zh.setdefault(w["w"], w["zh"])

    def sync_dict_map(d: dict) -> tuple[int, int]:
        synced = 0
        fixed_inflected = 0
        for k, entry in d.items():
            if k in curated_set or not isinstance(entry, list) or len(entry) < 3:
                continue
            if k in DICT_OVERRIDES:
                if entry[2] != DICT_OVERRIDES[k]:
                    entry[2] = list(DICT_OVERRIDES[k])
                    fixed_inflected += 1
                continue
            zh = updated_zh.get(k)
            if zh:
                if entry[2] != zh:
                    entry[2] = zh
                    synced += 1
                continue
            # 修复派生词（带词根 entry[3]）被大写缩写或人名/队名/病名覆盖的问题
            base = entry[3] if len(entry) >= 4 and isinstance(entry[3], str) else ""
            cur_zh = entry[2] if isinstance(entry[2], list) else []
            if base and k not in DICT_INFLECTED_KEEP and cur_zh:
                z0 = cur_zh[0]
                is_polluted = (
                    z0.startswith("abbr.")
                    or all(line.startswith("abbr.") for line in cur_zh)
                    or bool(DICT_POLLUTION_RE.search(z0))
                )
                if is_polluted:
                    base_zh = updated_zh.get(base)
                    if not base_zh and base in d and isinstance(d[base], list) and len(d[base]) >= 3:
                        base_zh = d[base][2]
                    if base_zh and entry[2] != base_zh:
                        entry[2] = list(base_zh)
                        fixed_inflected += 1
                        continue
            # 对剩余词典条目的单个词性行做生僻义降权与错字修正
            if cur_zh:
                cleaned_lines = []
                for raw_line in cur_zh:
                    pos, body = parse_pos_line(raw_line)
                    senses = [clean_sense_text(s) for s in split_senses(body) if s.strip()]
                    senses.sort(key=lambda s: (1 if OBSCURE_SENSE_RE.search(s) else 0))
                    cleaned_lines.append(f"{pos} {'、'.join(senses)}" if pos else "、".join(senses))
                if cleaned_lines != cur_zh:
                    entry[2] = cleaned_lines
                    synced += 1
        return synced, fixed_inflected

    dict_synced, dict_fixed = sync_dict_map(dict_data)
    ldict_synced, ldict_fixed = sync_dict_map(learning["dict"])

    lex_reordered = 0
    for k, ex_list in learning_ex.items():
        if k in curated_set or not ex_list or len(ex_list) <= 1:
            continue
        zh = updated_zh.get(k)
        if not zh:
            continue
        orig_order = [e["en"] for e in ex_list]
        p_pos, p_body = parse_pos_line(zh[0])
        p_group = normalize_pos_group(p_pos)
        p_senses = split_senses(p_body)
        top2 = p_senses[:2]
        rest_p = p_senses[2:]
        sec_senses = []
        for line in zh[1:]:
            sec_senses.extend(split_senses(parse_pos_line(line)[1]))
        scored_ex = []
        for idx, e in enumerate(ex_list):
            sc = 0.0
            hit_top2 = max((sense_match_score(s, e["zh"]) for s in top2), default=0.0)
            sc += hit_top2 * 4.0
            if hit_top2 == 0.0:
                hit_rest = max((sense_match_score(s, e["zh"]) for s in rest_p), default=0.0)
                sc += hit_rest * 2.0
            if sc == 0.0:
                hit_sec = max((sense_match_score(s, e["zh"]) for s in sec_senses), default=0.0)
                sc += hit_sec * 0.5
            sc += english_pos_cue(e["en"], [k]).get(p_group, 0.0) * 1.5
            wc = len(re.findall(r"[a-zA-Z]+", e["en"]))
            if 5 <= wc <= 12:
                sc += 0.3
            scored_ex.append((sc, -idx, e))
        scored_ex.sort(reverse=True)
        new_list = [x[2] for x in scored_ex]
        if [e["en"] for e in new_list] != orig_order:
            learning_ex[k] = new_list
            lex_reordered += 1

    CORE_FILE.write_text(json.dumps(core, ensure_ascii=False, separators=(",", ":")) + "\n", encoding="utf-8")
    LEARNING_FILE.write_text(json.dumps(learning, ensure_ascii=False, separators=(",", ":")) + "\n", encoding="utf-8")
    DICT_FILE.write_text(json.dumps(dict_data, ensure_ascii=False, separators=(",", ":")) + "\n", encoding="utf-8")
    if LEARNING_EX_FILE.exists():
        LEARNING_EX_FILE.write_text(json.dumps(learning_ex, ensure_ascii=False, separators=(",", ":")) + "\n", encoding="utf-8")

    print(f"core.json: 释义调整 {core_zh_chg}/{len(core['words'])}，例句重排 {core_ex_chg}/{len(core['words'])}")
    print(f"learning.patches: 释义调整 {patch_zh_chg}/{len(learning['patches'])}，例句重排 {patch_ex_chg}/{len(learning['patches'])}")
    print(f"learning.words: 释义调整 {learn_zh_chg}/{len(learning['words'])}，例句重排 {learn_ex_chg}/{len(learning['words'])}")
    print(f"learning-examples.json: 补充例句重排 {lex_reordered}/{len(learning_ex)}")
    print(f"dict 同步: dict.json {dict_synced} 条（派生词污染修复 {dict_fixed} 条），learning.dict {ldict_synced} 条（派生词污染修复 {ldict_fixed} 条）")


if __name__ == "__main__":
    main()
