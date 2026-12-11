# 词库的数据来源

扩展词库由 `node scripts/build-deck.mjs --learning` 生成，输出 `learning.json`。该命令保留原始 `core.json` 和 `dict.json`，生成扩展词条、词库成员和核心词库的内容修订。更新核心词库后应同时重新生成学习数据。

公共补充例句按词头存在 `learning-examples.json`。把 [WikiMatrix 英中原始句对](https://dl.fbaipublicfiles.com/laser/WikiMatrix/v1/WikiMatrix.en-zh.tsv.gz) 放到 `.cache/deck/` 后，运行 `node scripts/build-deck.mjs --fill-learning-examples`。脚本优先用 Tatoeba，再从 WikiMatrix 补充到五条，已有例句保留原排序。`--without-wiki` 只使用本地其他来源。`--audit-learning` 检查发布数据并把不足五句的词写入 `.cache/deck/learning-example-gaps.tsv`。用 `--require-five-examples` 验收五句覆盖，仍有缺口时返回非零退出码。

- WikiMatrix 来源于 Wikimedia，数据及论文见 [OPUS WikiMatrix](https://opus.nlpl.eu/datasets/WikiMatrix)（CC BY-SA 4.0）。补充数据按词头索引，`src` 中的末尾数字是原始英中压缩包解压后的行号，中文统一转成简体。音标继续用下文的发音词典。
- 编辑补句维护在 `deck/learning-example-additions.json`，构建时校验目标词形并去重。
- 人工恢复的核心词条维护在 `deck/learning-core-curated.json`，只收录指定的比喻义及对应的五条原创双语例句。
- `tatoeba-mt:<句子 id>` 和 `wikimatrix-mt:en-zh:<行号>` 标明英文原句出处，中文由 [Helsinki-NLP OPUS-MT](https://huggingface.co/Helsinki-NLP/opus-mt-en-zh)（Apache 2.0）离线翻译后经规则筛选。

离线翻译只用于补充缺口。先运行 `node scripts/build-deck.mjs --collect-learning-candidates`，再执行：

```sh
uv run --no-project --python 3.12 --with ctranslate2 --with sentencepiece python scripts/translate-learning-examples.py <已解压的CTranslate2模型目录> .cache/deck/example-candidates.jsonl .cache/deck/example-translations.jsonl
node scripts/build-deck.mjs --fill-learning-examples
```

使用 [OPUS-MT 的 CTranslate2 INT8 包](https://huggingface.co/Second-Dawn-Lab/owll-language-packs)，其中包含 `source.spm` 和 `target.spm`。如果 Tatoeba 英文候选仍不足，可以再次收集候选并加 `--wiki-english`，复用同一份离线翻译缓存。运行模块时只加载生成后的数据，无需安装翻译模型。

- 小学、义务教育和高中词库按教育部课标词汇范围选词。词头转录参考 [Reichen13 的课标词表](https://github.com/Reichen13/DictionaryByGPT4-Curriculum-Levels/tree/dc8da757e75d91b7b3ba951d22f553c06f8e353f/data)，其中适用的改编词表按 [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/) 提供。改动包括仅保留词头、统一大小写、拆分并列词、筛查和去重。小学和义务教育参考 2022 年版附录 3，高中参考 2017 年版 2020 年修订版附录 2 的带星词条，并包括义务教育范围。
- 四级、六级、考研、托福与雅思按 ECDICT 标签选词，六级包含四级范围。托福和雅思是备考选词。
- KET 词头选取参考 [Cambridge English A2 Key 词汇表](https://www.cambridgeenglish.org/Images/506886-a2-key-2020-vocabulary-list.pdf)（2025 年 8 月，© UCLES 2025）。提取仅使用词头，释义、音标与例句使用下列独立来源。
- 扩展词库数据构建筛查英文词头、中文释义及双语例句，并过滤主题相关内容。收录词数反映去重、筛查和词典覆盖后的结果。

`core.json`（词库）和 `dict.json`（例句里点词查的小词典）由 `scripts/build-deck.mjs` 生成，用到以下数据：

- 单词、中文释义、词形变化和词频：[ECDICT](https://github.com/skywind3000/ECDICT)，MIT 许可证，Copyright (c) Linwei。释义经过整理（每个词性只留前 3 个义项）。
- 美音音标（`us`）：[CMUdict](https://github.com/cmusphinx/cmudict)，BSD 许可证，Copyright (C) 1993-2015 Carnegie Mellon University。
- 英音音标（`uk`）：[Britfone](https://github.com/JoseLlarena/Britfone)，MIT 许可证，Copyright (c) Jose Llarena。
- 两份音标都只换了写法（ARPAbet 换成 IPA、符号统一成牛津学习词典的写法、重音号放到音节开头），读音没有改动，规则见 `scripts/phonetics.mjs`。整句音标是句中每个词的词典读音连起来，虚词在句中用词典里收的弱读。
- 例句（`src` 为 `tatoeba:<句子 id>`）：[Tatoeba](https://tatoeba.org) 的英文句子和中文翻译，CC BY 2.0 FR 许可证，原作者见 `https://tatoeba.org/sentences/show/<句子 id>`。中文已用 OpenCC 统一转成简体，句子本身没有改动。
- 例句（`src` 为 `extra`）：`deck/extra.json` 里补充的句子，给 Tatoeba 凑不满 5 条的词用，由 AI（Claude）按词写出、维护者抽查。 经审核替换的中英文例句记录在 `deck/example-replacements.json`，同样标记为 `extra`。

# 朗读用到的模型和程序

`tts/` 里的朗读服务（容器 vocab-tts）在构建镜像时下载这些，打包进镜像：

- 语音模型：[Kokoro-82M](https://huggingface.co/hexgrad/Kokoro-82M) v1.0，Apache 2.0 许可证，ONNX 版本来自 [onnx-community/Kokoro-82M-v1.0-ONNX](https://huggingface.co/onnx-community/Kokoro-82M-v1.0-ONNX)；用到其中的声音 af_heart（美音）、bf_emma（英音）。
- 英文注音：[misaki](https://github.com/hexgrad/misaki)，Apache 2.0 许可证；词性标注用 [spaCy](https://spacy.io) 和 en_core_web_sm，MIT 许可证。
- 词典查不到的词用 [eSpeak NG](https://github.com/espeak-ng/espeak-ng) 注音（GPL-3.0 许可证，作为独立程序在容器里运行）。
- 推理：[kokoro-onnx](https://github.com/thewh1teagle/kokoro-onnx)（MIT）和 [ONNX Runtime](https://onnxruntime.ai)（MIT）。
- 中文与中英混读语音：[Kokoro-82M-v1.1-zh](https://huggingface.co/hexgrad/Kokoro-82M-v1.1-zh)，Apache 2.0 许可证，INT8 ONNX 打包来自 [csukuangfj/kokoro-int8-multi-lang-v1_1](https://huggingface.co/csukuangfj/kokoro-int8-multi-lang-v1_1)（Apache 2.0），经 [sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx)（Apache 2.0）推理；用到其中的中文女声 `zf_001`（sid=3）。
