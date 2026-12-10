import { useEffect, useState } from "react";
import { api, errorText, request, type Home, type LearningDeck, type PlacementQuestion } from "../api";
import { root } from "../components/Nav";
import BackBar from "../components/BackBar";
import Icon from "../components/Icon";
import styles from "./LearningGuide.module.css";

type Step = "welcome" | "goal" | "quiz" | "result" | "choose" | "plan";
type Goal = "review" | "advance" | "other";
const levels = ["primary", "compulsory", "high", "cet4", "cet6"];
const groups = ["通用学习", "校内学习", "国内考试", "国际考试"];
const totalQuestions = 10;

export default function LearningGuide() {
  const params = new URLSearchParams(location.search);
  const guide = params.has("guide");
  const [step, setStep] = useState<Step>(params.has("choose") || !guide ? "choose" : "welcome");
  const [home, setHome] = useState<Home>();
  const [decks, setDecks] = useState<LearningDeck[]>([]);
  const [goal, setGoal] = useState<Goal>("review");
  const [target, setTarget] = useState("");
  const [questions, setQuestions] = useState<PlacementQuestion[]>([]);
  const [used, setUsed] = useState<string[]>([]);
  const [question, setQuestion] = useState<PlacementQuestion>();
  const [estimate, setEstimate] = useState(1);
  const [selected, setSelected] = useState("");
  const [count, setCount] = useState<number | "">(10);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    Promise.all([api.home(), request<LearningDeck[]>("/api/vocab/decks")])
      .then(([data, options]) => {
        setHome(data);
        setDecks(options);
        setSelected(data.deck.id);
        if (!data.showGuide) setCount(data.settings.planWords);
      })
      .catch((err) => setError(errorText(err)));
  }, []);

  function nextQuestion(pool: PlacementQuestion[], seen: string[], level: number) {
    return pool.filter((item) => !seen.includes(item.word))
      .sort((a, b) => Math.abs(a.level - level) - Math.abs(b.level - level))[0];
  }

  async function startQuiz() {
    setBusy(true);
    setError("");
    try {
      const pool = await request<PlacementQuestion[]>("/api/vocab/placement");
      if (pool.length < totalQuestions) throw new Error("评测题暂时不足，可以直接选择词库。");
      const initial = Math.max(0, levels.indexOf(target));
      const level = target && levels.includes(target) ? initial : 1;
      setQuestions(pool);
      setEstimate(level);
      setUsed([]);
      setQuestion(nextQuestion(pool, [], level));
      setStep("quiz");
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  const suggested = decks.find((deck) => deck.id === (target || levels[Math.min(4, Math.floor(estimate) + (goal === "advance" ? 1 : 0))]));
  const alternate = decks.find((deck) => deck.id === (suggested?.id === "core" ? "compulsory" : target ? "core" : levels[Math.max(0, Math.floor(estimate) - 1)]))
    ?? decks.find((deck) => deck.id === "core");
  const chosen = decks.find((deck) => deck.id === selected);
  const validCount = typeof count === "number" && Number.isInteger(count) && count >= 1 && count <= 100;

  function answer(option: string) {
    if (!question) return;
    const seen = [...used, question.word];
    const delta = option === question.answer ? 0.65 : -0.65;
    const level = Math.min(4, Math.max(0, estimate + delta));
    setEstimate(level);
    setUsed(seen);
    if (seen.length >= totalQuestions) {
      setSelected(target || levels[Math.min(4, Math.floor(level) + (goal === "advance" ? 1 : 0))]);
      setStep("result");
    } else {
      setQuestion(nextQuestion(questions, seen, Math.round(level)));
    }
  }

  async function save(withPlan: boolean) {
    if (!home || !chosen || (withPlan && !validCount)) return;
    setBusy(true);
    setError("");
    try {
      await request("/api/vocab/learning", {
        method: "PUT",
        body: JSON.stringify({ deck: selected, planWords: withPlan ? count : 0, complete: guide }),
      });
      if (withPlan) {
        // 读取切换后的词库与计划，避免拿上一个词库的进度决定是否开学。
        const current = await api.home();
        if (current.plan || (current.settings.startN || current.nextN) <= current.deck.total) {
          if (!current.plan) await api.createPlan({ keepCurrent: true });
          location.href = root + "study/";
          return;
        }
      }
      location.href = root;
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }

  return (
    <main className={`content stack ${styles.guide}`}>
      <BackBar href={home?.showGuide ? root + "?later" : root} label={home?.showGuide ? "稍后再选" : "返回学习首页"} />
      {home && (
        <section className="card stack">
          {step === "welcome" && <>
            <h1>选一个适合你的词库</h1>
            <p>做 10 道小题看看从哪里开始，或直接选择你想学的词库。</p>
            <button onClick={() => setStep("goal")}>测一下，帮我选</button>
            <button className="secondary" onClick={() => setStep("choose")}>我自己选词库</button>
          </>}
          {step === "goal" && <>
            <h1>你现在最想做什么？</h1>
            <div className="actions">
              {([["review", "巩固基础"], ["advance", "突破提升"], ["other", "其他目标"]] as const).map(([value, label]) =>
                <button key={value} aria-pressed={goal === value} className={goal === value ? "" : "secondary"} onClick={() => {
                  setGoal(value);
                  if (value !== "other") setTarget("");
                }}>{label}</button>)}
            </div>
            {goal === "other" && <label>我的学习目标
              <select value={target} onChange={(event) => setTarget(event.target.value)}>
                <option value="">还没想好</option>
                {decks.filter((deck) => deck.group !== "通用学习" && deck.id !== "primary").map((deck) =>
                  <option key={deck.id} value={deck.id}>{deck.id === "compulsory" ? "中考" : deck.id === "high" ? "高考" : deck.name}</option>)}
              </select>
            </label>}
            <button onClick={startQuiz} disabled={busy}>开始评测</button>
            <button className="secondary" onClick={() => setStep("choose")} disabled={busy}>直接选词库</button>
          </>}
          {step === "quiz" && question && <>
            <p className="muted">第 {used.length + 1} / {totalQuestions} 题</p>
            <h1>{question.word}</h1>
            <p>选择这个词的意思</p>
            <div className={styles.options}>
              {question.options.map((option) => <button className="secondary" key={option} onClick={() => answer(option)}>{option}</button>)}
              <button className="secondary" onClick={() => answer("")}>不认识</button>
            </div>
            <button className="secondary" onClick={() => setStep("choose")}>跳过评测，自己选</button>
          </>}
          {step === "result" && <>
            <h1>推荐你从这里开始</h1>
            <p><strong>{suggested?.name}</strong></p>
            <p className="muted">{target ? "这套词库对应你的学习目标。可以先试学一批，再按需要换库。" : goal === "advance" ? "根据这次答题，推荐试试稍有挑战的词汇。" : "根据这次答题，推荐从这套词汇巩固基础。"}</p>
            <button onClick={() => setStep("plan")}>使用推荐</button>
            {alternate && alternate.id !== selected && <button className="secondary" onClick={() => {
              setSelected(alternate.id);
              setStep("plan");
            }}>选择备选 · {alternate.name}</button>}
            <button className="secondary" onClick={() => setStep("choose")}>查看全部词库</button>
          </>}
          {step === "choose" && <>
            <h1>选择词库</h1>
            <div className={styles.groups}>
              {groups.map((group) => <fieldset className={styles.group} key={group}>
                <legend>{group}</legend>
                {decks.filter((deck) => deck.group === group).map((deck) => <label className={styles.deck} key={deck.id}>
                  <input className={styles.radio} type="radio" name="deck" checked={selected === deck.id} onChange={() => setSelected(deck.id)} />
                  <span className={styles.deckMain}>
                    <strong>{deck.name}</strong>
                    <small>{deck.learned} / {deck.total} 词{home.deck.id === deck.id && " · 当前词库"}</small>
                  </span>
                  <span className={styles.check} aria-hidden="true"><Icon name="check" size={15} /></span>
                </label>)}
              </fieldset>)}
            </div>
            {home.plan && selected !== home.deck.id && <p className="muted">切回原词库后，可以继续未完成的计划。</p>}
            <div className={styles.chooseActions}>
              <button disabled={busy} className="secondary" onClick={() => setStep("goal")}>做个评测</button>
              <button disabled={!chosen || busy || (!guide && selected === home.deck.id)} onClick={() => guide ? setStep("plan") : save(false)}>{guide ? "下一步" : "确认切换"}</button>
            </div>
          </>}
          {step === "plan" && <>
            <h1>制定学习计划</h1>
            <p>词库 · {chosen?.name}</p>
            <div className="actions">
              {[5, 10, 20].map((value, index) => <button key={value} aria-pressed={count === value} className={count === value ? "" : "secondary"} onClick={() => setCount(value)}>
                {["轻松", "常规", "集中"][index]} {value} 词
              </button>)}
            </div>
            <label>每次学几个新词 <input type="number" min="1" max="100" value={count} onChange={(event) => setCount(event.target.value === "" ? "" : Number(event.target.value))} /></label>
            <button disabled={!validCount || busy} onClick={() => save(true)}>保存并开始</button>
            <button disabled={busy} className="secondary" onClick={() => setStep("choose")}>重新选词库</button>
          </>}
          {error && <p className="error" role="alert">{error}</p>}
        </section>
      )}
      {!home && <p role={error ? "alert" : "status"}>{error || "加载中…"}</p>}
    </main>
  );
}
