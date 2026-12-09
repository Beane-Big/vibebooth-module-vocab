"""Extract headwords only from curriculum transcriptions and the A2 Key PDF."""
import argparse
import json
import re
from pathlib import Path

import pdfplumber


def curriculum_heads(entries):
    for entry in entries:
        base = re.sub(r"\([^)]*\)", "", entry).replace("*", "").strip().lower()
        yield from re.split(r"\s*/\s*", base)


def ket_heads(pdf):
    with pdfplumber.open(pdf) as document:
        # The alphabetical list follows the introduction. Each column has
        # flush-left headwords and indented example text.
        for page in document.pages[3:23]:
            for left, right in ((40, 296), (307, 560)):
                column = page.crop((left, 30, right, 770))
                lines = column.extract_text_lines(return_chars=True)
                if not lines:
                    continue
                margin = min(line["x0"] for line in lines)
                for line in lines:
                    if line["x0"] > margin + 3:
                        continue
                    head = line["text"].split(" (", 1)[0].strip().lower()
                    if " (" not in line["text"]:
                        continue
                    yield from re.split(r"\s*/\s*", head)


def clean(entries):
    return sorted({word for word in entries if re.fullmatch(r"[a-z]+(?:[ '\-][a-z]+)*", word)})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("curriculum", type=Path)
    parser.add_argument("high_school", type=Path)
    parser.add_argument("ket_pdf", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    curriculum = json.loads(args.curriculum.read_text(encoding="utf8"))
    senior = json.loads(args.high_school.read_text(encoding="utf8"))
    second_level = curriculum["level2_entries"]
    third_level = curriculum["level3_entries"]
    primary = clean(curriculum_heads(second_level[:second_level.index("zero")]))
    # The transcript interleaves numeral rows near the end of the alphabetic list.
    end = next(i for i, w in enumerate(third_level) if w.lower().replace("0", "o").rstrip("* ") == "zoo")
    numeral_rows = {"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}
    tail = [w for w in third_level[1590:end] if w.lower() not in numeral_rows]
    compulsory = clean([*primary, *curriculum_heads([*third_level[:1590], *tail, "zoo"])])
    high = clean([*compulsory, *curriculum_heads(senior["required_entries"]), *curriculum_heads(senior["selective_required_entries"])])
    ket = clean(ket_heads(args.ket_pdf))
    result = dict(primary=primary, compulsory=compulsory, high=high, ket=ket)
    print({key: len(words) for key, words in result.items()})
    args.output.write_text(json.dumps(result, separators=(",", ":")) + "\n", encoding="utf8")


if __name__ == "__main__":
    main()
