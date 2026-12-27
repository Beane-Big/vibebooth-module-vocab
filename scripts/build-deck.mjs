// 生成内置词库 backend/deck/core.json：node scripts/build-deck.mjs（npm run deck）。
// 只在更新词库时运行，平时构建镜像不需要；生成的文件提交到仓库里。
// 数据来源（许可证见 backend/deck/NOTICE.md）：
//   - 单词、释义、词形变化：ECDICT（MIT），按词频字段 frq 取前 3000 名里的纯字母词，按字母顺序排
//   - 音标：美音 CMUdict，英音 Britfone，见 scripts/phonetics.mjs
//   - 例句：Tatoeba 的中英句对（CC BY 2.0 FR），中文统一转成简体
//   - 例句里点词弹出的小词典 backend/deck/dict.json：例句里出现的每个词的音标和 ECDICT 释义
//   - Tatoeba 凑不够的例句：deck/extra.json，人工整理（AI 生成后抽查），来源记为 extra
// 下载的原始数据放在 .cache/deck/，已在 .gitignore 里。
import { createReadStream, createWriteStream, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { Readable } from "node:stream";
import { pipeline } from "node:stream/promises";
import { createGunzip } from "node:zlib";
import * as OpenCC from "opencc-js";
import bz2 from "unbzip2-stream";
import { isHeteronym, loadUK, loadUS, phoneticOf, sentencePhonetic, sources as phoneticSources } from "./phonetics.mjs";

const root = resolve(import.meta.dirname, "..");
const cache = join(root, ".cache", "deck");
const out = join(root, "backend", "deck", "core.json");
const dictOut = join(root, "backend", "deck", "dict.json");
const extraFile = join(root, "deck", "extra.json");
const wordReplacementsFile = join(root, "deck", "word-replacements.json");

const TOP = 3000; // 词频前多少名
const learning = process.argv.includes("--learning");
const examTags = { cet4: ["cet4"], cet6: ["cet4", "cet6"], graduate: ["ky"], toefl: ["toefl"], ielts: ["ielts"] };
const audit = process.argv.includes("--audit-learning");
const requireExamples = process.argv.includes("--require-two-examples");
const requireFiveExamples = process.argv.includes("--require-five-examples");
const withoutWiki = process.argv.includes("--without-wiki");
const examplePoolOut = join(root, "backend", "deck", "learning-examples.json");
const exampleEditsFile = join(root, "deck", "learning-example-additions.json");
const curatedCoreFile = join(root, "deck", "learning-core-curated.json");
const fillExamples = process.argv.includes("--fill-learning-examples");
const collectExamples = process.argv.includes("--collect-learning-candidates");
const wikiCandidates = process.argv.includes("--wiki-english");
const translatedFile = join(cache, "example-translations.jsonl");
const PER_WORD = 5; // 每个词存几条例句，用户在 2–5 条之间选
const tatoeba = "https://downloads.tatoeba.org/exports/per_language";
const sources = {
  "ecdict.csv": "https://raw.githubusercontent.com/skywind3000/ECDICT/master/ecdict.csv",
  "eng_sentences.tsv": `${tatoeba}/eng/eng_sentences.tsv.bz2`,
  "cmn_sentences.tsv": `${tatoeba}/cmn/cmn_sentences.tsv.bz2`,
  "eng-cmn_links.tsv": `${tatoeba}/eng/eng-cmn_links.tsv.bz2`,
  ...phoneticSources,
};

async function download(name, url) {
  const file = join(cache, name);
  if (existsSync(file)) return file;
  console.log(`下载 ${url}`);
  const archive = file + ".bz2";
  let body;
  if (url.endsWith(".bz2") && existsSync(archive)) {
    body = createReadStream(archive);
  } else {
    const res = await fetch(url);
    if (!res.ok) throw new Error(`${url}: HTTP ${res.status}`);
    body = Readable.fromWeb(res.body);
  }
  const temp = file + ".part";
  await pipeline(url.endsWith(".bz2") ? body.pipe(bz2()) : body, createWriteStream(temp));
  const { renameSync } = await import("node:fs");
  renameSync(temp, file);
  return file;
}

async function* lines(file) {
  yield* createInterface({ input: createReadStream(file, "utf8"), crlfDelay: Infinity });
}

// 解析 CSV 的一行（ECDICT 的字段里有逗号和引号，没有跨行的字段）。
function parseCsv(line) {
  const cells = [];
  let cur = "";
  let quoted = false;
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quoted) {
      if (c === '"' && line[i + 1] === '"') (cur += '"'), i++;
      else if (c === '"') quoted = false;
      else cur += c;
    } else if (c === '"') quoted = true;
    else if (c === ",") cells.push(cur), (cur = "");
    else cur += c;
  }
  cells.push(cur);
  return cells;
}

// 释义：每个词性只留前 3 个义项，最多 3 个词性；有词性比例（pos 字段）时按比例排序，常用的在前。
function cleanTranslation(tr, pos) {
  const share = Object.fromEntries(
    pos
      .split("/")
      .filter(Boolean)
      .map((x) => x.split(":"))
      .map(([k, v]) => [k, Number(v)]),
  );
  const short = {
    v: ["vt", "vi", "v"],
    n: ["n"],
    j: ["a", "adj"],
    r: ["adv", "ad"],
    i: ["prep"],
    c: ["conj"],
    p: ["pron"],
    u: ["int", "interj"],
    m: ["aux", "v.aux", "modal", "num"],
    d: ["art", "det"],
  };
  const weight = (tag) => {
    for (const [k, tags] of Object.entries(short)) if (tags.includes(tag)) return share[k] ?? 0;
    return 0;
  };
  const items = [];
  const senses = (text) =>
    text
      .split(/[,，;；]/)
      .map((s) => s.trim())
      .filter((s) => s && !s.startsWith("["))
      .slice(0, 3);
  // 标了词性的行全是专业义（以 [计]、[医] 这类领域标记开头，比如 a 只有“art. [计] 累加器, 加法器…”）、
  // 又有没标词性的普通释义（a 的“第一个字母 A; 一个; 第一的”）时，用普通释义，词性借专业义那行的。
  let general = 0;
  let domainTag = "";
  const untagged = [];
  for (const raw of tr.split("\\n")) {
    const line = raw.replace(/\\r$/, "").trim();
    const m = line.match(/^([a-z]+(?:\.[a-z]+)?)\.\s*(.*)$/);
    if (!m) {
      if (line) untagged.push(line);
      continue;
    }
    const normTag = m[1] === "v.aux" || m[1] === "modal" ? "aux" : m[1];
    if (m[2].startsWith("[")) domainTag ||= normTag;
    else general++;
    const list = senses(m[2]);
    if (list.length) items.push({ tag: normTag, text: `${normTag}. ${list.join("、")}`, w: weight(normTag) });
  }
  const plain = untagged.map(senses).filter((list) => list.length);
  if (!general && domainTag && plain.length) {
    items.length = 0;
    for (const list of plain) items.push({ tag: domainTag, text: `${domainTag}. ${list.join("、")}`, w: 0 });
  }
  return items
    .map((x, i) => ({ ...x, i }))
    .sort((a, b) => b.w - a.w || a.i - b.i)
    .slice(0, 3)
    .map((x) => x.text);
}

const names = /\b(Tom|Mary|John|Ken|Jack|Mike|Bob|Bill|Jim|Mr|Mrs|Ms)\b/;
const tokens = (t) => new Set(t.toLowerCase().match(/[a-z']+/g) ?? []);

// 词内例句去重：过滤同义改写、只换人称/时态/缩写、以及中文翻译几乎一致的重复例句。
const stopWords = new Set(
  "a an the is am are was were be been being have has had do does did will would shall should can could may might must to of in on at for with by from as into about like through after over between out against during without before under around among i me my mine myself you your yours yourself he him his himself she her hers herself it its itself we us our ours ourselves they them their theirs themselves this that these those there here who whom whose which what where when why how all any both each few more most other some such no nor not only own same so than too very just don't doesn't didn't won't wouldn't can't couldn't shouldn't isn't aren't wasn't weren't haven't hasn't hadn't i'm i've i'll i'd you're you've you'll you'd he's she's it's we're they're that's there's here's let's don doesn didn won wouldn couldn shouldn isn aren wasn weren haven hasn hadn re ve ll m s t d and or but if because while although though since until unless ever never always often usually sometimes really quite much many every very well get got getting make made take took give gave come came go went".split(
    " ",
  ),
);

function normEn(s) {
  return s
    .toLowerCase()
    .replace(/[\u2018\u2019]/g, "'")
    .replace(/\bcan't\b/g, "cannot")
    .replace(/\bwon't\b/g, "will not")
    .replace(/n't\b/g, " not")
    .replace(/'ll\b/g, " will")
    .replace(/'re\b/g, " are")
    .replace(/'ve\b/g, " have")
    .replace(/'m\b/g, " am")
    .replace(/'d\b/g, " would")
    .replace(/'s\b/g, "")
    .replace(/[^a-z0-9\s]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

function stemEn(w) {
  if (w.length <= 3) return w;
  if (w.endsWith("ies") && w.length > 4) return w.slice(0, -3) + "y";
  if (w.endsWith("ing") && w.length > 5) return w.slice(0, -3);
  if (w.endsWith("ed") && w.length > 4) return w.slice(0, -2);
  if (w.endsWith("es") && w.length > 4 && /(shes|ches|xes|zes|sses)$/.test(w)) return w.slice(0, -2);
  if (w.endsWith("s") && !w.endsWith("ss") && w.length > 3) return w.slice(0, -1);
  return w;
}

function editSim(a, b) {
  if (!a || !b) return 0;
  if (a === b) return 1;
  const la = a.length;
  const lb = b.length;
  const maxLen = Math.max(la, lb);
  // 长度差距过大时不可能达到阈值，提前剪枝
  if (Math.min(la, lb) / maxLen < 0.55) return 0;
  let prev = new Uint16Array(lb + 1);
  let curr = new Uint16Array(lb + 1);
  for (let j = 0; j <= lb; j++) prev[j] = j;
  for (let i = 1; i <= la; i++) {
    curr[0] = i;
    const ca = a.charCodeAt(i - 1);
    for (let j = 1; j <= lb; j++) {
      const cost = ca === b.charCodeAt(j - 1) ? 0 : 1;
      const del = prev[j] + 1;
      const ins = curr[j - 1] + 1;
      const sub = prev[j - 1] + cost;
      curr[j] = del < ins ? (del < sub ? del : sub) : ins < sub ? ins : sub;
    }
    [prev, curr] = [curr, prev];
  }
  return 1 - prev[lb] / maxLen;
}

function setInter(a, b) {
  let n = 0;
  const [small, large] = a.size <= b.size ? [a, b] : [b, a];
  for (const x of small) if (large.has(x)) n++;
  return n;
}

function exampleFeatures(en, zh, targetStems) {
  const raw = tokens(en);
  const ne = normEn(en);
  const words = ne ? ne.split(" ") : [];
  const fourGrams = new Set();
  for (let i = 0; i + 4 <= words.length; i++) fourGrams.add(words.slice(i, i + 4).join(" "));
  const content = new Set();
  for (const w of words) {
    if (!w || w.length <= 2 || stopWords.has(w)) continue;
    const st = stemEn(w);
    if (targetStems.has(w) || targetStems.has(st)) continue;
    content.add(st);
  }
  const nz = zh.replace(/[\s\p{P}\p{S}]+/gu, "");
  const zhChars = new Set([...nz]);
  const zhBigrams = new Set();
  for (let i = 0; i + 1 < nz.length; i++) zhBigrams.add(nz.slice(i, i + 2));
  return { raw, ne, fourGrams, content, nz, zhChars, zhBigrams };
}

function isSimilarExample(a, b) {
  // 1. 原始词元高度重合
  const rawInter = setInter(a.raw, b.raw);
  if (rawInter / (a.raw.size + b.raw.size - rawInter) >= 0.48) return true;
  // 2. 连续 4 个英文词完全相同（同一固定搭配/模板句反复出现，如 from beginning to end）
  if (a.fourGrams.size && b.fourGrams.size && setInter(a.fourGrams, b.fourGrams) >= 1) return true;
  // 3. 规范化英文编辑距离很近（如只换人称/缩写/单复数/数字）
  const enSim = editSim(a.ne, b.ne);
  if (enSim >= 0.65) return true;
  // 4. 除去目标词与停用词后的实词明显重合
  const minContent = Math.min(a.content.size, b.content.size);
  if (minContent >= 2) {
    const ci = setInter(a.content, b.content);
    if (ci >= 2) {
      const cJac = ci / (a.content.size + b.content.size - ci);
      const cOvl = ci / minContent;
      if (cJac >= 0.5 || cOvl >= 0.65) return true;
    }
  } else if (minContent === 1) {
    // 较短句只有一个实词且完全被另一句包含，搭配中等编辑相似度即判重复（如 financial analyst）
    if (setInter(a.content, b.content) === 1 && (enSim >= 0.52 || editSim(a.nz, b.nz) >= 0.52)) return true;
  }
  // 5. 中文翻译高度相似（捕获英文同义改写但意思几乎一样的句子）
  if (a.nz.length >= 4 && b.nz.length >= 4) {
    if (editSim(a.nz, b.nz) >= 0.62) return true;
    if (a.zhBigrams.size >= 3 && b.zhBigrams.size >= 3) {
      const bi = setInter(a.zhBigrams, b.zhBigrams);
      if (bi / (a.zhBigrams.size + b.zhBigrams.size - bi) >= 0.42) return true;
    }
    const minC = Math.min(a.zhChars.size, b.zhChars.size);
    if (minC >= 5 && setInter(a.zhChars, b.zhChars) / minC >= 0.7) return true;
  }
  return false;
}

// 过滤不适合家庭/学习及自媒体发布的例句（色情低俗、自杀自残、恐袭凶杀、毒品赌博、涉政敏感、外网平台、粗口脏话）。
const unsafeExamplePatterns = [
  /(口交|做爱|性交|性传播|强奸|猥亵|妓女|嫖|色情|黄片|裸体|脱衣|内裤|胸罩|乳房|缩胸|高潮|避孕|堕胎|流产|卖淫|荡妇|情妇|婊子|网袜|\b(oral sex|blowjob|porn|rape|raped|prostitute|prostitution|whore|slut|naked|nude|orgasm|condom|abortion|intercourse|sexy|sexually transmitted|breast reduction|stripper|stripped and|stripped to the waist|breasts|nipple|penis|vagina|panties|thong|thongs|fishnet|erotic|masturbat\w*)\b)/i,
  /(自杀|轻生|割腕|上吊|跳楼|切腹|服毒|自残|\b(suicide|kill myself|kill himself|kill herself|commit suicide|hang himself|hang herself|slit.*wrist|seppuku)\b)/i,
  /(恐怖主义|恐怖分子|恐怖份子|恐袭|炸弹|轰炸|催泪弹|爆炸物|原子弹|暗杀|屠杀|大屠杀|连环杀手|杀手|谋杀|枪击|开枪|射杀|砍死|捅死|勒死|毒死|中了枪|\b(terrorist|terrorism|bombs?|bombed|bombing|tear-gas|massacre|assassinate|assassination|serial killer|murder|murderer|murdered|mass shooting|school shooting|shooting victim|shot dead|behead|torture)\b)/i,
  /(毒品|吸毒|贩毒|大麻|可卡因|海洛因|鸦片|冰毒|赌场|赌博|博彩|瘾君子|\b(cocaine|heroin|marijuana|cannabis|opium|opiate|meth|drug dealer|drug problem|selling drugs|addicted to drugs|gamble|gambling|casino)\b)/i,
  /(最高领袖|最高领导人|独裁|政变|政权|抗议|游行示威|示威游行|罢工|推翻|颠覆|纳粹|希特勒|斯大林|毛泽东|习近平|特朗普|川普|拜登|普京|普丁|奥巴马|台湾|台币|西藏|新疆|香港|钓鱼岛|朝鲜|以色列|巴勒斯坦|加沙|乌克兰|俄罗斯|苏联|共产党|国民党|民主党|共和党|自由主义|人权|言论自由|审查|封锁|禁止.*访问|\b(hitler|nazi|stalin|mao|trump|biden|putin|obama|taiwan|taiwanese|tibet|xinjiang|hong kong|north korea|israel|palestine|gaza|ukraine|russia|russian|soviet|communist|protest|protested|protesting|dictator|dictatorship|regime|coup|overthrow|censorship|human rights|free speech|supreme leader|democrat|democrats|republican|republicans)\b)/i,
  /(推特|脸书|油管|谷歌|维基百科|电报|暗网|\b(youtube|twitter|facebook|instagram|tiktok|whatsapp|telegram|google|reddit|netflix|wikipedia|wechat|douyin)\b)/i,
  /(他妈的|混蛋|蠢货|白痴|滚开|去死|闭嘴|婊子|瞎BB|不屌|找个毛|鬼话|\b(fuck|fucking|shit|bullshit|damn|bitch|bastard|asshole|crap|hell|shut up|idiot|moron)\b)/i,
];
// 无论目标词是什么都过滤的怪异语料（Tatoeba 网站自夸、世界语口号、圣经古英语、以及会触发 G2P 空音素的巴哈伊/整点冒号写法）。
const alwaysOddPatterns = [
  /(\b(ye|thee|thou|thy|thine|hath|doth|tatoeba|esperanto)\b|世界语|\bbaha['’]?is?\b|巴哈伊|\b\d{1,2}:00\b)/i,
];
// 对普通词过滤的不适宜主题（战争伤残暴力武器、死亡绝症车祸悲剧、犯罪虐待家暴霸凌歧视、酗酒吸烟抑郁厌世、宗教布道）。
// 若目标词本身（forms）属于该主题词（如 war / death / cancer / crime），则允许其正常造句。
const softUnsafePatterns = [
  /(\b(war|wars|wartime|battlefield|weapons?|guns?|rifles?|pistols?|bullets?|shoot|shooting|shot|stab|stabbed|blood|bleeding|bleed|bloody|wound|wounded|wounds|amputat\w*|crippled|tortur\w*|slaughter\w*|kill|killed|killing|killer|kills|corpse|dead body|execution|executed|hang him|hanged|assault|kidnap\w*|hostage|bomb|explosion|exploded|grenade|missile|nuclear|invasion|invaded|massacre|genocide|riot|riots)\b|战争|打仗|战场|手臂.*失去|失去.*(手臂|胳膊|腿|眼睛|生命)|断臂|断腿|伤残|残废|开枪|枪杀|中枪|子弹|手枪|步枪|刺死|捅|流血|鲜血|血淋淋|杀害|杀死|杀了|杀人|尸体|处决|绞死|绑架|人质|爆炸|手榴弹|导弹|核武器|侵略|暴动|屠杀)/i,
  /(\b(died|dying|death|dead|funeral|grave|graveyard|cemetery|coffin|cancer|tumor|leukemia|fatal|drown|drowned|drowning|starved|starving to death|lost his life|lost her life|lost their lives|passed away|heart attack|overdose|poisoned|poisoning|tragedy|tragic|widow|orphan)\b|死了|死去|死亡|去世|丧生|丧命|失踪|葬礼|坟墓|墓地|棺材|癌症|肿瘤|白血病|致命|溺死|淹死|饿死|毒死|中毒|心脏病发作|寡妇|孤儿|悲剧)/i,
  /(\b(abuse|abused|abusing|domestic violence|hit a child|hitting a child|beat his|beat her|bully|bullied|bullying|racism|racist|slavery|slave|slaves|robbery|robbed|mugged|burglar|arson|fraud|bribe|bribery|smuggl\w*|prisoner|inmate|convict|guilty of|sentenced to|death penalty|jail|prison|divorce|divorced|adultery|cheat on|cheating on|revenge|vengeance)\b|虐待|家暴|打孩子|打老婆|打妻子|霸凌|欺凌|种族歧视|种族主义|奴隶|抢劫|入室盗窃|纵火|诈骗|贿赂|走私|囚犯|死刑|坐牢|监狱|离婚|出轨|通奸|报复|复仇)/i,
  /(\b(drunk|drunken|alcoholic|alcoholism|hangover|cigarette|cigarettes|cigar|tobacco|smoking|depressed|depression|hopeless|worthless|hate myself|hate my life|kill you|i hate you|go to hell)\b|喝醉|醉酒|酗酒|酒鬼|宿醉|香烟|抽烟|吸烟|烟草|抑郁|绝望|厌世|恨死|讨厌自己|去死)/i,
  /(\b(god knows|jesus|christ|bible|satan|devil|demon|sinners?)\b|耶稣|基督|撒旦|魔鬼|地狱|罪人|上帝知道|天晓得)/i,
];
const benignExamplePattern = /(with the naked eye|to the naked eye|film crew is shooting|as if to complain)/i;
function isUnsafeExample(en, zh, forms = []) {
  const text = `${en} || ${zh}`;
  if (benignExamplePattern.test(en) && !/(口交|自杀|婊子|避孕套|堕胎|恐怖|毒品)/.test(text)) return false;
  if (unsafeExamplePatterns.some((re) => re.test(text))) return true;
  if (alwaysOddPatterns.some((re) => re.test(text))) return true;
  const wordInherent = forms.some((f) => softUnsafePatterns.some((re) => re.test(f)));
  if (!wordInherent && softUnsafePatterns.some((re) => re.test(text))) return true;
  return false;
}

const learningTopicPatterns = [
  /\b(politic\w*|election\w*|electoral|parliament\w*|government\w*|president\w*|congress\w*|senat\w*|cabinet minister|prime minister|campaign rally|army|military|soldier\w*|combat|attack\w*|fight\w*|assassin\w*|sex|sexual\w*|porn\w*|discriminat\w*|sexist|sexism|misogyn\w*|misandr\w*|racial slur|racial stereotype|gender stereotype)\b/i,
  /政治|竞选|大选|议会|国会|参议院|总统|首相|总理|内阁|政府|军队|士兵|军事|武装|枪械|杀人|谋杀|殴打|斗殴|打斗|暴力|色情|性行为|性侵|性骚扰|男女对立|厌女|厌男|歧视|性别刻板|种族偏见|性别偏见|重男轻女|男尊女卑/,
  /\b(?:men|women|boys|girls) (?:are|can|should|must) (?:always |never |naturally |inherently |only )/i,
  /(?:男人|女人|男性|女性|男生|女生)(?:天生|都应该|都不应该|就应该|只适合|不适合)|(?:男性|女性|男人|女人)(?:优于|劣于)/,
];

function unsuitableLearning(text) {
  return [unsafeExamplePatterns, softUnsafePatterns, alwaysOddPatterns, learningTopicPatterns]
    .some((patterns) => patterns.some((pattern) => pattern.test(text)));
}

function readCuratedCore() {
  const curated = JSON.parse(readFileSync(curatedCoreFile, "utf8"));
  for (const [key, { zh, examples }] of Object.entries(curated)) {
    if (!/^[a-z]+$/.test(key)) throw new Error(`人工恢复的词头格式错误：${key}`);
    const headword = new RegExp(`\\b${key}\\b`, "gi");
    if (!zh.length || zh.some(unsuitableLearning) || examples.length !== PER_WORD ||
        new Set(examples.map((e) => e.en.trim().toLowerCase())).size !== PER_WORD ||
        examples.some((e) => !e.en || !e.zh || e.en.replace(headword, "") === e.en ||
          unsuitableLearning(e.en.replace(headword, "") + " " + e.zh))) {
      throw new Error(`人工恢复词条的释义或例句未通过检查：${key}`);
    }
  }
  return curated;
}

function safeSenses(senses) {
  return senses.flatMap((sense) => {
    const match = /^(\S+\. )(.+)$/.exec(sense);
    if (!match) return unsuitableLearning(sense) ? [] : [sense];
    const retained = match[2].split("、").filter((item) => !unsuitableLearning(item));
    const combined = match[1] + retained.join("、");
    return retained.length && !unsuitableLearning(combined) ? [combined] : [];
  });
}

// 先采集 Tatoeba 的直连中英句对，再用带置信度的 WikiMatrix 补充较少见的词。
async function* supplementalPairs() {
  const paths = {};
  for (const name of ["eng_sentences.tsv", "cmn_sentences.tsv", "eng-cmn_links.tsv"]) {
    paths[name] = await download(name, sources[name]);
  }
  const chinese = new Map();
  for await (const line of lines(paths["cmn_sentences.tsv"])) {
    const [id, , zh] = line.split("\t");
    if (zh) chinese.set(id, zh);
  }
  const links = new Map();
  for await (const line of lines(paths["eng-cmn_links.tsv"])) {
    const [en, cmn] = line.split("\t");
    if (chinese.has(cmn) && !links.has(en)) links.set(en, cmn);
  }
  for await (const line of lines(paths["eng_sentences.tsv"])) {
    const [id, , en] = line.split("\t");
    if (links.has(id)) yield { quality: 1.5, en, rawZh: chinese.get(links.get(id)), src: `tatoeba:${id}` };
  }
  if (!withoutWiki) yield* wikiPairs();
  if (existsSync(translatedFile)) {
    for await (const line of lines(translatedFile)) {
      const { en, zh, src } = JSON.parse(line);
      yield { quality: 1.05, en, rawZh: zh, src };
    }
  }
}

async function* wikiPairs() {
  const corpus = join(cache, "WikiMatrix.en-zh.tsv.gz");
  const gz = createReadStream(corpus);
  const stream = createGunzip();
  gz.on("error", (err) => stream.destroy(err));
  gz.pipe(stream);
  let lineNo = 0;
  for await (const line of createInterface({ input: stream, crlfDelay: Infinity })) {
    lineNo++;
    const [score, en, rawZh] = line.split("\t");
    yield { quality: Number(score), en, rawZh, src: `wikimatrix:en-zh:${lineNo}` };
  }
}

async function* englishCandidates() {
  if (wikiCandidates) {
    for await (const { en, src, quality } of wikiPairs()) {
      if (quality >= 1.02) yield { en, src: src.replace("wikimatrix:", "wikimatrix-mt:") };
    }
    return;
  }
  const english = await download("eng_sentences.tsv", sources["eng_sentences.tsv"]);
  for await (const line of lines(english)) {
    const [id, , en] = line.split("\t");
    yield { en, src: `tatoeba-mt:${id}` };
  }
}

const phraseTokens = (text) => text.toLowerCase().replace(/[‘’]/g, "'").match(/[a-z]+(?:['-][a-z]+)*/g) ?? [];

// 同时匹配单词及多词词条，避免把词组拆成互不相干的单词。
function matchingHeadwords(tokens, byForm, maxLength) {
  const matches = new Set();
  for (let start = 0; start < tokens.length; start++) {
    let phrase = "";
    for (let end = start; end < Math.min(tokens.length, start + maxLength); end++) {
      phrase += (end === start ? "" : " ") + tokens[end];
      for (const word of byForm.get(phrase) ?? []) matches.add(word);
    }
  }
  return matches;
}

// 只导出确有缺口的词所命中的英文候选，供离线翻译，不传递学习记录。
async function collectLearningCandidates(words, additions) {
  const wanted = new Map();
  const candidates = new Map();
  const existingSentences = new Set();
  let maxLength = 1;
  for (const word of words) {
    if (word.ex.length + (additions[word.w]?.length ?? 0) >= PER_WORD) continue;
    candidates.set(word.w, new Map());
    for (const e of [...word.ex, ...(additions[word.w] ?? [])]) existingSentences.add(e.en);
    for (const form of new Set([word.w, ...word.forms].map((form) => phraseTokens(form).join(" ")))) {
      maxLength = Math.max(maxLength, form.split(" ").length);
      if (!wanted.has(form)) wanted.set(form, []);
      wanted.get(form).push(word.w);
    }
  }
  for await (const { en, src } of englishCandidates()) {
    if (!en || en.length > 140 || !/^[A-Z].*[.!?]$/.test(en) || /[\[\]{}<>|=\\/]|\b\d{3,}\b/.test(en) || existingSentences.has(en)) continue;
    const tokens = phraseTokens(en);
    if (tokens.length < 4 || tokens.length > 20) continue;
    const hits = matchingHeadwords(tokens, wanted, maxLength);
    if (!hits.size || unsuitableLearning(en)) continue;
    const score = Math.abs(tokens.length - 9) + (en.slice(1).match(/\b[A-Z][a-z]+/g)?.length ?? 0);
    for (const key of hits) {
      const list = candidates.get(key);
      if (list.has(en)) continue;
      list.set(en, { src, en, score });
      if (list.size > (wikiCandidates ? 4 : 10)) {
        const worst = [...list.values()].reduce((a, b) => a.score <= b.score ? b : a);
        list.delete(worst.en);
      }
    }
  }
  const unique = new Map();
  for (const list of candidates.values()) {
    for (const { src, en } of list.values()) unique.set(src, { src, en });
  }
  const path = join(cache, "example-candidates.jsonl");
  writeFileSync(path, [...unique.values()].map((row) => JSON.stringify(row)).join("\n") + "\n");
  console.log(`已导出 ${unique.size} 条英文候选至 ${path}`);
}

// 从现有释义提取中文词义锚点，用于剔除含目标英文词但译文错行的语料。
function translationAnchors(senses) {
  return [...new Set(senses.flatMap((sense) => sense.replace(/[（(][^）)]*[）)]/g, "").match(/\p{Script=Han}+/gu) ?? [])
    .map((term) => term.replace(/^(?:使|很)/, "").replace(/[的地得]$/, ""))
    .filter((term) => term.length > 1))];
}

// 补句只处理当前发布词库的缺口，保留已筛查的原句和核心词库的视频序号。
async function fillLearningExamples(words, dict) {
  const toSimplified = OpenCC.Converter({ from: "tw", to: "cn" });
  const pending = new Map();
  const byForm = new Map();
  const knownAnchors = new Map(Object.entries(dict).map(([word, [, , zh]]) => [word, translationAnchors(zh)]));
  const additions = existsSync(examplePoolOut) ? JSON.parse(readFileSync(examplePoolOut, "utf8")) : Object.create(null);
  let maxLength = 1;
  for (const word of words) {
    const anchors = translationAnchors(word.zh);
    for (const form of [word.w, ...word.forms]) {
      if (!knownAnchors.has(form)) knownAnchors.set(form, anchors);
    }
    const existing = [...word.ex, ...(additions[word.w] ?? [])];
    if (existing.length >= PER_WORD) continue;
    const forms = new Set([word.w, ...word.forms].map((form) => phraseTokens(form).join(" ")));
    // 多词词头自身的组成词不用于判定两句是否重复。
    const stems = new Set([...forms].flatMap((form) =>
      form.split(" ").flatMap((token) => [token, stemEn(token)])));
    pending.set(word.w, { anchors, count: PER_WORD - existing.length, stems, seen: existing.map((e) => exampleFeatures(e.en, e.zh, stems)), candidates: [] });
    for (const form of forms) {
      maxLength = Math.max(maxLength, form.split(" ").length);
      if (!byForm.has(form)) byForm.set(form, []);
      byForm.get(form).push(word.w);
    }
  }
  // 编辑补句按词头绑定，避免一个专门写给词组的句子被误用到组内单词。
  const edits = JSON.parse(readFileSync(exampleEditsFile, "utf8"));
  for (const [word, pairs] of Object.entries(edits)) {
    const entry = pending.get(word);
    if (!entry) continue;
    for (const [en, zh] of pairs) {
      const features = exampleFeatures(en, zh, entry.stems);
      if (unsuitableLearning(en + " " + zh) || entry.seen.some((example) => isSimilarExample(example, features))) continue;
      entry.candidates.push({ en, zh, src: "extra", features, rank: 2 });
    }
  }
  for await (const { quality, en, rawZh, src } of supplementalPairs()) {
    if (!(quality >= 1.05) || !en || !rawZh || en.length > 150 || rawZh.length > 90) continue;
    if (!/^[A-Z].*[.!?]$/.test(en) || !/^[\p{Script=Han}“（]/u.test(rawZh)) continue;
    if (/[\[\]{}<>|=\\/]|\b\d{3,}\b/.test(en) || /[\[\]{}<>|=\\/]|\b\d{3,}\b/.test(rawZh)) continue;
    const tokens = phraseTokens(en);
    if (tokens.length < 4 || tokens.length > 24 || /[^\x20-\x7e‘’“”—–]/.test(en)) continue;
    const matches = matchingHeadwords(tokens, byForm, maxLength);
    if (!matches.size) continue;
    const zh = toSimplified(rawZh.trim());
    const han = zh.match(/\p{Script=Han}/gu)?.length ?? 0;
    if (han < Math.max(4, tokens.length * 0.55) || han / zh.length < 0.65 || unsuitableLearning(en + " " + zh)) continue;
    if (/\b(?:lord|quran|allah|holy|buddha|marxis\w*|partisan\w*)\b|真主|菩萨|圣经|古兰经|基督教|马克思|政党|弃婴|灼伤/.test((en + " " + zh).toLowerCase())) continue;
    const properNames = en.slice(1).match(/\b[A-Z][a-z]+/g)?.length ?? 0;
    const content = [...new Set(tokens)].filter((token) => !stopWords.has(token) && knownAnchors.get(token)?.length);
    const aligned = content.filter((token) => knownAnchors.get(token).some((term) => zh.includes(term))).length;
    const mined = !src.startsWith("tatoeba:");
    if (mined && aligned < Math.max(1, Math.ceil(content.length * 0.3))) continue;
    const rank = quality + 0.2 * aligned / Math.max(1, content.length) - Math.abs(tokens.length - 9) * 0.009 - properNames * 0.015;
    for (const key of matches) {
      const entry = pending.get(key);
      if (mined && !entry.anchors.some((term) => zh.includes(term))) continue;
      const candidates = entry.candidates;
      if (candidates.length === 8 && candidates.at(-1).rank >= rank) continue;
      const features = exampleFeatures(en, zh, entry.stems);
      if (entry.seen.some((e) => isSimilarExample(e, features))) continue;
      const duplicate = candidates.findIndex((e) => isSimilarExample(e.features, features));
      if (duplicate >= 0 && candidates[duplicate].rank >= rank) continue;
      if (duplicate >= 0) candidates.splice(duplicate, 1);
      candidates.push({ en, zh, rank, features, src });
      candidates.sort((a, b) => b.rank - a.rank);
      if (candidates.length > 8) candidates.pop();
    }
  }

  const us = loadUS(await download("cmudict.dict", phoneticSources["cmudict.dict"]));
  const uk = loadUK(await download("britfone.csv", phoneticSources["britfone.csv"]));
  for (const [word, { count, candidates }] of pending) {
    if (!candidates.length) continue;
    const appended = candidates.slice(0, count).map(({ en, zh, src }) => ({
      en, zh, src, us: sentencePhonetic(us, en), uk: sentencePhonetic(uk, en),
    }));
    additions[word] = [...(additions[word] ?? []), ...appended];
  }
  writeFileSync(examplePoolOut, JSON.stringify(additions) + "\n");
}

// ecdict 逐行读 ECDICT，返回每一行的字段对象。
async function* ecdict(file) {
  let header;
  for await (const line of lines(file)) {
    const cells = parseCsv(line);
    if (!header) {
      header = cells;
      continue;
    }
    yield Object.fromEntries(header.map((h, i) => [h, cells[i] ?? ""]));
  }
}

// 词形变化里的原形（exchange 字段的 0:），例如 comprises → comprise。
const lemmaOf = (r) => r.exchange.split("/").find((x) => x.startsWith("0:"))?.slice(2);

async function main() {
  if (audit || fillExamples || collectExamples || requireExamples || requireFiveExamples) {
    const core = JSON.parse(readFileSync(out, "utf8"));
    const data = JSON.parse(readFileSync(join(root, "backend", "deck", "learning.json"), "utf8"));
    const published = [...core.words.map((w) => Object.hasOwn(data.patches, w.w) ? data.patches[w.w] : w), ...data.words];
    if (fillExamples) await fillLearningExamples(published, data.dict);
    const additions = existsSync(examplePoolOut) ? JSON.parse(readFileSync(examplePoolOut, "utf8")) : {};
    if (collectExamples) {
      await collectLearningCandidates(published, additions);
      return;
    }
    for (const word of published) {
      const extra = (additions[word.w] ?? []).slice(0, Math.max(0, PER_WORD - word.ex.length));
      const forms = [word.w, ...word.forms].map((form) => ` ${phraseTokens(form).join(" ")} `);
      const seen = new Set(word.ex.map((e) => phraseTokens(e.en).join(" ")));
      for (const example of extra) {
        const normalized = phraseTokens(example.en).join(" ");
        if (!example.zh || !forms.some((form) => ` ${normalized} `.includes(form)) || seen.has(normalized)) {
          throw new Error(`补充例句无翻译、未命中词形或重复：${word.w} / ${example.src}`);
        }
        seen.add(normalized);
        word.ex.push(example);
      }
    }
    const curated = readCuratedCore();
    const flagged = published.filter((w) => {
      if (Object.hasOwn(curated, w.w)) {
        const expected = curated[w.w];
        return JSON.stringify(w.zh) !== JSON.stringify(expected.zh) || w.ex.length !== PER_WORD ||
          w.ex.some((e, i) => e.en !== expected.examples[i].en || e.zh !== expected.examples[i].zh);
      }
      return unsuitableLearning(w.w) || w.zh.some(unsuitableLearning) ||
        w.ex.some((e) => unsuitableLearning(e.en + " " + e.zh));
    });
    const flaggedDict = Object.entries(data.dict).filter(([word, [, , zh]]) =>
      Object.hasOwn(curated, word) ? JSON.stringify(zh) !== JSON.stringify(curated[word].zh) :
        unsuitableLearning(word) || zh.some(unsuitableLearning));
    if (flagged.length || flaggedDict.length) {
      throw new Error(`内容筛查未通过：${flagged.map((w) => w.w).join(", ")}；查词记录：${flaggedDict.map(([w]) => w).join(", ")}`);
    }
    console.log(`内容规则检查通过：${published.length} 条词卡，${Object.keys(data.dict).length} 条查词记录`);
    const short = published.filter((word) => word.ex.length < PER_WORD);
    const gapFile = join(cache, "learning-example-gaps.tsv");
    mkdirSync(cache, { recursive: true });
    writeFileSync(gapFile, short.map(({ w, ex }) => `${w}\t${ex.length}`).join("\n") + (short.length ? "\n" : ""));
    console.log(`五条例句：${published.length - short.length}/${published.length}；不足：${short.length}，见 ${gapFile}`);
    if ((requireFiveExamples && short.length) || (requireExamples && published.some((word) => word.ex.length < 2))) process.exitCode = 1;
    return;
  }
  mkdirSync(cache, { recursive: true });
  const files = {};
  for (const [name, url] of Object.entries(sources)) files[name] = await download(name, url);
  const us = loadUS(files["cmudict.dict"]);
  const uk = loadUK(files["britfone.csv"]);

  // 1. 选词（按 deck/word-replacements.json 原位替换敏感词，保持总词数与字母顺序稳定）
  const wordReplacements = existsSync(wordReplacementsFile) ? JSON.parse(readFileSync(wordReplacementsFile, "utf8")) : {};
  const excludedWords = new Set(Object.keys(wordReplacements));
  const includedWords = new Set(Object.values(wordReplacements));
  const words = [];
  const seenWords = new Set();
  const memberships = learning
    ? JSON.parse(readFileSync(join(root, "deck", "learning-headwords.json"), "utf8"))
    : {};
  const core = learning ? JSON.parse(readFileSync(out, "utf8")) : null;
  const coreWords = new Set(core?.words.map((w) => w.w));
  const explicit = new Set([...Object.values(memberships).flat(), ...coreWords]);
  const excludedLearning = new Set();
  if (learning) for (const id of Object.keys(examTags)) memberships[id] = [];
  for await (const r of ecdict(files["ecdict.csv"])) {
    const key = learning ? r.word.toLowerCase() : r.word;
    if (!(learning ? /^[a-z]+(?:[ '\x2d][a-z]+)*$/ : /^[a-z]+$/).test(key) || (!learning && excludedWords.has(key))) continue;
    const tags = r.tag.split(" ");
    const exams = learning ? Object.keys(examTags).filter((id) => examTags[id].some((tag) => tags.includes(tag))) : [];
    const frq = Number(r.frq);
    const forced = includedWords.has(r.word);
    if (learning ? !explicit.has(key) && exams.length === 0 && (!frq || frq > 5000) : !forced && (!frq || frq > TOP)) continue;
    if (seenWords.has(key)) continue;
    const forms = new Set([key]);
    for (const x of r.exchange.split("/")) {
      const [k, v] = x.split(":");
      if ("pdi3rst".includes(k) && /^[a-z]+$/.test(v ?? "")) forms.add(v);
    }
    let zh = cleanTranslation(r.translation, r.pos);
    if (learning && (unsuitableLearning(key) || excludedWords.has(key))) {
      excludedLearning.add(key);
      continue;
    }
    if (learning) {
      zh = safeSenses(zh);
      if (!zh.length) excludedLearning.add(key);
    }
    if (!zh.length) continue;
    const pos = isHeteronym([us, uk], r.word) ? zh[0].split(" ")[0] : "";
    seenWords.add(key);
    for (const id of exams) memberships[id].push(key);
    words.push({ frq: frq || 999999, w: key, us: phoneticOf(us, key, pos), uk: phoneticOf(uk, key, pos), zh, forms: [...forms] });
  }
  const missingReplacements = learning ? [] : [...includedWords].filter((w) => !seenWords.has(w));
  if (missingReplacements.length) throw new Error(`替换词在 ECDICT 中缺失或无有效释义：${missingReplacements.join(", ")}`);
  words.sort((a, b) => a.frq - b.frq || (a.w < b.w ? -1 : 1));
  console.log(`选出 ${words.length} 个词`);

  // 2. 中英句对
  const toSimplified = OpenCC.Converter({ from: "tw", to: "cn" });
  const eng = new Map();
  for await (const line of lines(files["eng_sentences.tsv"])) {
    const [id, , text] = line.split("\t");
    eng.set(id, text);
  }
  const cmn = new Map();
  for await (const line of lines(files["cmn_sentences.tsv"])) {
    const [id, , text] = line.split("\t");
    cmn.set(id, text);
  }
  const pairs = new Map();
  for await (const line of lines(files["eng-cmn_links.tsv"])) {
    const [e, c] = line.split("\t");
    if (eng.has(e) && cmn.has(c) && !pairs.has(e)) pairs.set(e, c);
  }
  // 按单词建索引，只收 3 到 20 个词的句子；4 到 14 个词的优先。
  const index = new Map();
  const phrases = new Set(words.filter((w) => w.w.includes(" ")).map((w) => w.w));
  const maxPhrase = Math.max(1, ...[...phrases].map((w) => w.split(" ").length));
  for (const id of pairs.keys()) {
    const n = eng.get(id).split(/\s+/).length;
    if (n < 3 || n > 20) continue;
    const sentence = eng.get(id);
    const indexed = tokens(sentence);
    if (phrases.size) {
      const parts = normEn(sentence).split(" ");
      for (let i = 0; i < parts.length; i++) {
        for (let size = 2; size <= maxPhrase && i + size <= parts.length; size++) {
          const phrase = parts.slice(i, i + size).join(" ");
          if (phrases.has(phrase)) indexed.add(phrase);
        }
      }
    }
    for (const t of indexed) {
      if (!index.has(t)) index.set(t, []);
      index.get(t).push(id);
    }
  }

  // 3. 每个词挑例句：长度接近 8 个词、不带常见人名、用原形的优先，过滤敏感句并去掉几乎重复的句子。
  const extra = existsSync(extraFile) ? JSON.parse(readFileSync(extraFile, "utf8")) : {};
  // 按原句来源替换审核过的例句，保留它原来的选句位置。
  const replacements = JSON.parse(readFileSync(join(root, "deck", "example-replacements.json"), "utf8"));
  let short = 0;
  const deck = words.map((x, i) => {
    const ids = new Set(x.forms.flatMap((f) => index.get(f) ?? []));
    const scored = [...ids]
      .map((id) => {
        const en = eng.get(id);
        const n = en.split(/\s+/).length;
        let s = Math.abs(n - 8) + (n < 4 || n > 14 ? 10 : 0) + (names.test(en) ? 4 : 0) + (tokens(en).has(x.w) ? 0 : 1);
        return { id, en, s };
      })
      .sort((a, b) => a.s - b.s || a.en.length - b.en.length);
    const ex = [];
    const seen = [];
    const targetStems = new Set(x.forms.flatMap((f) => [f, stemEn(f)]));
    for (const c of [...scored, ...(extra[x.w] ?? []).map((e) => ({ ...e, extra: true }))]) {
      const zh = c.extra ? c.zh : toSimplified(cmn.get(pairs.get(c.id)));
      const src = c.extra ? "extra" : `tatoeba:${c.id}`;
      const rawOverride = replacements[src];
      const overridden = rawOverride && ("en" in rawOverride ? rawOverride : rawOverride[x.w]);
      if (rawOverride && !overridden) continue;
      const finalEn = overridden ? overridden.en : c.en;
      const finalZh = overridden ? overridden.zh : zh;
      if (learning ? unsuitableLearning(finalEn + " " + finalZh) : !c.extra && !overridden && isUnsafeExample(finalEn, finalZh, x.forms)) continue;
      const feat = exampleFeatures(finalEn, finalZh, targetStems);
      if (seen.some((s) => isSimilarExample(s, feat))) continue;
      seen.push(feat);
      ex.push({ en: finalEn, zh: finalZh, src: overridden ? "extra" : src });
      if (ex.length === PER_WORD) break;
    }
    if (ex.length < PER_WORD) short++;
    return { n: 0, f: i + 1, w: x.w, us: x.us, uk: x.uk, zh: x.zh, forms: x.forms, ex };
  });
  // 学习按字母顺序：n 是字母顺序的序号，f 是词频名次（出选择题时挑词频相近的干扰项）。
  deck.sort((a, b) => (a.w < b.w ? -1 : 1));
  deck.forEach((x, i) => (x.n = i + 1));
  // 4. 小词典：例句里出现的词（和它们的原形）查 ECDICT，点例句里的词时显示。
  const want = new Set(deck.flatMap((x) => x.ex.flatMap((e) => [...tokens(e.en)])));
  const curated = learning ? readCuratedCore() : {};
  if (learning) {
    for (const { examples } of Object.values(curated)) {
      for (const e of examples) for (const token of tokens(e.en)) want.add(token);
    }
    for (const w of core.words) for (const e of w.ex) {
      if (!unsuitableLearning(e.en + " " + e.zh)) for (const token of tokens(e.en)) want.add(token);
    }
  }
  const dict = {};
  const lemmas = new Set();
  const add = (r) => {
    const allSenses = cleanTranslation(r.translation, r.pos);
    const zh = learning ? safeSenses(allSenses) : allSenses;
    const lemma = lemmaOf(r);
    if (lemma && lemma !== r.word) lemmas.add(lemma);
    // 只有“xx 的过去式”这类释义的变形词，记下原形，弹框里显示原形的释义。
    // ECDICT 里专有名词是大写开头（Sunday、English），查的时候统一用小写；小写词条优先。
    const key = r.word.toLowerCase();
    if ((dict[key] && r.word !== key) || (learning && (unsuitableLearning(key) || !zh.length))) return;
    const ph = [phoneticOf(us, key), phoneticOf(uk, key)];
    dict[key] = lemma && lemma !== r.word ? [...ph, zh, lemma] : [...ph, zh];
  };
  for await (const r of ecdict(files["ecdict.csv"])) if (want.has(r.word.toLowerCase())) add(r);
  for await (const r of ecdict(files["ecdict.csv"])) if (lemmas.has(r.word) && !dict[r.word.toLowerCase()]) add(r);
  if (!learning) writeFileSync(dictOut, JSON.stringify(dict) + "\n");

  // 5. 整句音标：句中每个词的词典读音按顺序连起来，美音、英音各一份。
  for (const x of deck) for (const e of x.ex) Object.assign(e, { us: sentencePhonetic(us, e.en), uk: sentencePhonetic(uk, e.en) });
  mkdirSync(join(root, "backend", "deck"), { recursive: true });
  if (learning) {
    const byWord = new Map(deck.map((w) => [w.w, w]));
    const candidates = deck.filter((w) => !coreWords.has(w.w) && w.ex.length >= 2 && /^[a-z]+$/.test(w.w))
      .sort((a, b) => a.f - b.f);
    const patches = Object.create(null);
    const replaced = new Set();
    for (const word of core.words) {
      const zh = safeSenses(word.zh);
      const safe = (e) => !unsuitableLearning(e.en + " " + e.zh);
      const ex = word.ex.filter(safe);
      if (ex.length < 2) {
        for (const example of (byWord.get(word.w)?.ex ?? [])) {
          if (ex.every((e) => e.en !== example.en)) ex.push(example);
          if (ex.length === 2) break;
        }
      }
      if (excludedLearning.has(word.w) || unsuitableLearning(word.w) || !zh.length || ex.length < 2) {
        const replacement = candidates.shift();
        if (!replacement) throw new Error("核心词库没有可用的替换词");
        patches[word.w] = { ...replacement, n: word.n, f: word.f };
        replaced.add(replacement.w);
      } else if (zh.length !== word.zh.length || zh.some((sense, i) => sense !== word.zh[i]) || ex.length !== word.ex.length || ex.some((e, i) => e !== word.ex[i])) {
        patches[word.w] = { ...word, zh, ex, forms: word.forms.filter((form) => !unsuitableLearning(form)) };
      }
    }
    const memberKeys = new Set();
    for (const [id, words] of Object.entries(memberships)) {
      const missing = [...new Set(words)].filter((w) => !seenWords.has(w) && !coreWords.has(w));
      console.log(`${id} 筛除或缺少释义：${missing.length}`);
      memberships[id] = [...new Set(words)].filter((w) => {
        if (excludedLearning.has(w) || unsuitableLearning(w)) return false;
        if (patches[w] && patches[w].w !== w) return false;
        return seenWords.has(w) || coreWords.has(w);
      }).sort();
      for (const w of memberships[id]) memberKeys.add(w);
    }
    const compactDict = Object.fromEntries(Object.entries(dict).filter(([w]) => !unsuitableLearning(w)));
    // 先按常规分配替换词，再原位恢复指定词条，避免其他编号跟着改变。
    const originalCoreWords = new Map(core.words.map((word) => [word.w, word]));
    for (const [key, { zh, examples }] of Object.entries(curated)) {
      const original = originalCoreWords.get(key);
      const replacement = patches[key];
      if (!original) throw new Error(`核心词库缺少待恢复词条：${key}`);
      if (replacement && replacement.w !== key) {
        replaced.delete(replacement.w);
        memberKeys.add(replacement.w);
      }
      const ex = examples.map(({ en, zh }) => ({
        en, zh, src: "extra", us: sentencePhonetic(us, en), uk: sentencePhonetic(uk, en),
      }));
      patches[key] = { ...original, zh, forms: [key], ex };
      compactDict[key] = [original.us, original.uk, zh];
    }
    writeFileSync(join(root, "backend", "deck", "learning.json"), JSON.stringify({
      memberships, patches, words: deck.filter((w) => memberKeys.has(w.w) && !replaced.has(w.w)
        && !coreWords.has(w.w)), dict: compactDict,
    }) + "\n");
    console.log("学习词库词数", Object.fromEntries(Object.entries(memberships).map(([id, words]) => [id, words.length])));
    return;
  }
  writeFileSync(out, JSON.stringify({ id: "core", name: "核心 3000 词", words: deck }) + "\n");
  console.log(`已写入 ${out}，${short} 个词例句不足 ${PER_WORD} 条`);

  const missing = deck.filter((x) => x.ex.length < PER_WORD).map((x) => `${x.w}\t${x.ex.length}`);
  writeFileSync(join(cache, "short.tsv"), missing.join("\n") + "\n");
  const noPh = (k) => deck.filter((x) => !x[k]).map((x) => x.w);
  console.log(`词库里没有美音的词：${noPh("us").join(" ") || "无"}；没有英音的词：${noPh("uk").join(" ") || "无"}`);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
