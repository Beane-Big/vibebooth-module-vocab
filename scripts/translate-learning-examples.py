"""Translate public English example candidates with an offline OPUS-MT model."""
import argparse
import json
from pathlib import Path

import ctranslate2
import sentencepiece as spm


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("model", type=Path, help="CTranslate2 model directory with source.spm and target.spm")
    parser.add_argument("candidates", type=Path, help="JSONL records with en and src")
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    source = spm.SentencePieceProcessor(model_file=str(args.model / "source.spm"))
    target = spm.SentencePieceProcessor(model_file=str(args.model / "target.spm"))
    model = ctranslate2.Translator(
        str(args.model), device="cpu", compute_type="int8", inter_threads=4, intra_threads=2
    )
    with args.candidates.open(encoding="utf8") as stream:
        rows = [json.loads(line) for line in stream if line.strip()]
    # 复用已完成的离线翻译，按来源和原句判断候选是否有变动。
    completed = set()
    if args.output.exists():
        with args.output.open(encoding="utf8") as stream:
            for line in stream:
                row = json.loads(line)
                completed.add((row["src"], row["en"]))
    rows = [row for row in rows if (row["src"], row["en"]) not in completed]
    with args.output.open("a", encoding="utf8") as output:
        for start in range(0, len(rows), 96):
            batch = rows[start:start + 96]
            # OPUS-MT 多目标模型需要显式指定简体中文。
            inputs = [["▁", ">>cmn_Hans<<", *source.encode(row["en"], out_type=str), "</s>"] for row in batch]
            results = model.translate_batch(inputs, max_batch_size=24, beam_size=2, max_decoding_length=128)
            for row, result in zip(batch, results):
                output.write(json.dumps({**row, "zh": target.decode(result.hypotheses[0])}, ensure_ascii=False) + "\n")
            output.flush()
            if (start // 96) % 8 == 0:
                print(f"{start + len(batch)}/{len(rows)}", flush=True)


if __name__ == "__main__":
    main()
