// 保存补句前的卡片长度，用于把已保存的旧页码迁移到同一个词。
import { execFileSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { resolve } from "node:path";

const root = resolve(import.meta.dirname, "..");
const revision = process.argv[2];
if (!revision || !/^[a-f0-9]{7,40}$/.test(revision)) throw new Error("请指定补句前的提交哈希");
const load = (file) => JSON.parse(execFileSync("git", ["show", `${revision}:${file}`], {
  cwd: root, maxBuffer: 30 * 1024 * 1024, encoding: "utf8",
}));
const core = load("backend/deck/core.json");
const data = load("backend/deck/learning.json");
const supplemental = load("backend/deck/learning-examples.json");
const words = [...core.words.map((word) => data.patches[word.w] ?? word), ...data.words];
const lengths = Object.fromEntries(words.map(({ w, ex }) => [
  w, ex.length + Math.min(supplemental[w]?.length ?? 0, Math.max(0, 2 - ex.length)),
]));
writeFileSync(resolve(root, "backend/deck/legacy-example-lengths.json"), JSON.stringify(lengths) + "\n");
