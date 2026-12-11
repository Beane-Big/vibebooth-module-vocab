import { Fragment, useLayoutEffect, useRef, type ReactNode } from "react";
import { phOf, type Word } from "../api";
import { showWord } from "./WordPopup";
import styles from "./WordCard.module.css";

// 一张学习卡片，版式照着视频：单词页是居中的大字单词、音标和释义；例句页顶部一行小字写着单词和释义，
// 中间是大字例句（目标词加重），下面是中文。example 为 -1 时是单词页，否则是第几条例句。
// sentencePh 为真时例句下面加一行整句音标（设置里可以关）。
// progress 显示在右上角（学到第几个词，比如 2 / 20），percent 是卡片顶部细进度条的进度；footer 是卡片底部的按钮行；
// corner 放在左上角（专注模式的退出按钮）。字号跟着卡片的宽和高一起变：卡片大（横屏、宽屏）字就大；
// 长句子按这个字号放不下时整体缩小一点（--fit），保证不出滚动条、不被裁掉。
export default function WordCard({
  word,
  example,
  accent,
  sentencePh = false,
  hideText = false,
  progress,
  percent,
  footer,
  corner,
}: {
  word: Word;
  example: number;
  accent: string;
  sentencePh?: boolean;
  hideText?: boolean;
  progress?: string;
  percent?: number;
  footer?: ReactNode;
  corner?: ReactNode;
}) {
  const ex = example >= 0 ? word.ex[example] : undefined;
  const ph = phOf(ex ?? word, accent);
  const body = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = body.current;
    if (!el) return;
    const fit = () => {
      let f = 1;
      el.style.setProperty("--fit", "1");
      while (f > 0.5 && (el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1)) {
        f -= 0.05;
        el.style.setProperty("--fit", f.toFixed(2));
      }
    };
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => ro.disconnect();
  }, [word, example, sentencePh, hideText, accent]);
  return (
    <div className={styles.card}>
      {percent !== undefined && <span className={styles.progressBar} style={{ width: `${percent}%` }} />}
      <div className={styles.top}>
        {corner}
        <span className={styles.no}>{word.n}</span>
        <span className={styles.head}>{ex && word.w}</span>
        {progress && <span className={styles.progress}>{progress}</span>}
      </div>
      {ex && word.zh.length > 0 && (
        <div className={styles.headMeanings}>
          {word.zh.map((z) => (
            <span key={z} className={styles.headZhItem}>
              {z}
            </span>
          ))}
        </div>
      )}
      {ex ? (
        <>
          <div ref={body} className={styles.body}>
            <p className={styles.sentence}>{hideText ? "· · ·" : <Highlight text={ex.en} forms={word.forms} accent={accent} />}</p>
            {sentencePh && ph && !hideText && <p className={styles.sentencePh}>[ {ph} ]</p>}
            <p className={styles.zh}>{ex.zh}</p>
          </div>
        </>
      ) : (
        <div ref={body} className={styles.body}>
          <p className={styles.word}>{hideText ? "· · ·" : word.w}</p>
          {ph && !hideText && <p className={styles.ph}>[ {ph} ]</p>}
          <div className={styles.meaning}>
            {word.zh.map((z) => (
              <p key={z}>{z}</p>
            ))}
          </div>
        </div>
      )}
      {footer && <div className={styles.footer}>{footer}</div>}
    </div>
  );
}

// 把句子里的目标词（含变形）加重显示；每个词都可以点，点了弹出音标、释义和朗读（WordPopup）。
export function Highlight({ text, forms, accent }: { text: string; forms: string[]; accent: string }) {
  const set = new Set(forms);
  return (
    <>
      {text.split(/([A-Za-z][A-Za-z']*)/).map((part, i) => {
        if (i % 2 === 0) return <Fragment key={i}>{part}</Fragment>;
        const Tag = set.has(part.toLowerCase()) ? "strong" : "span";
        return (
          <Tag key={i} className={styles.tok} data-w={part} onClick={(e) => showWord(part, e.currentTarget, accent)}>
            {part}
          </Tag>
        );
      })}
    </>
  );
}

// 页面列表：每个词一张单词页，后面跟 n 条例句页（词库里不够 n 条时有几条算几条）。
export type Page = { word: Word; example: number };
export function pagesOf(words: Word[], examples: number): Page[] {
  return words.flatMap((word) => [{ word, example: -1 }, ...word.ex.slice(0, examples).map((_, i) => ({ word, example: i }))]);
}

// 改变例句数时，页码应仍指向同一个词；当前例句被隐藏时回到该词的最后一张可见卡。
export function remapPage(words: Word[], pos: number, previous: number, current: number): number {
  if (previous === current || !words.length) return pos;
  const oldPages = pagesOf(words, previous);
  const page = oldPages[Math.min(pos, oldPages.length - 1)];
  const visibleExample = Math.min(page.example, current - 1);
  return pagesOf(words, current).findIndex(({ word, example }) => word === page.word && example === visibleExample);
}
