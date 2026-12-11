import { useEffect, useRef, useState } from "react";
import { api, durationText, errorText, modeNames, modes, type Mode, type Plan, type Settings, type WithWords, type Word } from "../api";
import ModePicker from "../components/ModePicker";
import Player from "../components/Player";
import Quiz from "../components/Quiz";
import { useStudyTimer } from "../components/useStudyTimer";
import { root } from "../components/Nav";
import WordList from "../components/WordList";
import { remapPage } from "../components/WordCard";
import styles from "./pages.module.css";

// 上次计划测试选的题型记在这台设备上，下次默认选上。
const planModesKey = "vocab.planTestModes";
function savedPlanModes(): Mode[] {
  try {
    const list = (localStorage.getItem(planModesKey) ?? "").split(",").filter((m): m is Mode => (modes as string[]).includes(m));
    if (list.length) return list;
  } catch {
    // 读不到就用默认
  }
  return ["look"];
}
function savePlanModes(list: Mode[]) {
  try {
    localStorage.setItem(planModesKey, list.join(","));
  } catch {
    // 存不了就算了
  }
}

// 学习当前计划：先用滑卡或自动播放学完这批词，再做计划测试（只测这批词），最后看结果。答错的词后端放进错题本。
export default function Study() {
  const [settings, setSettings] = useState<Settings>();
  const [plan, setPlan] = useState<WithWords<Plan>>();
  const [phase, setPhase] = useState<"learn" | "pick" | "test" | "result">("learn");
  const [mode, setMode] = useState<Mode[]>(savedPlanModes);
  const [order, setOrder] = useState<Word[]>([]); // 测试时打乱顺序，开始测试时定下来
  const [start, setStart] = useState(0);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const pendingPosition = useRef(Promise.resolve());
  useStudyTimer(plan?.item.id, phase === "learn");

  useEffect(() => {
    api
      .home()
      .then(async (home) => {
        if (!home.plan) {
          location.href = root;
          return;
        }
        setSettings(home.settings);
        let p = await api.plan(home.plan.id);
        const examples = p.item.finishedAt ? p.item.examples : home.settings.examples;
        const start = remapPage(p.words, p.item.pos, p.item.examples, examples);
        if (p.item.learnedAt) {
          setPhase("pick");
          // 即使停在第一张卡，“再学一遍”也已经开始。
          if (p.words.length && new URLSearchParams(location.search).has("again")) {
            try {
              await api.savePlanPos(p.item.id, start, false, examples);
              p = { ...p, item: { ...p.item, relearning: true } };
              setPhase("learn");
            } catch (err) {
              setError(errorText(err));
            }
          }
        }
        setStart(start);
        p = { ...p, item: { ...p.item, examples } };
        setPlan(p);
      })
      .catch((err) => setError(errorText(err)));
  }, []);

  if (!plan || !settings) {
    return (
      <>
        <main className="content">{error ? <p className="error">{error}</p> : <p className="muted">加载中…</p>}</main>
      </>
    );
  }
  const { item, words } = plan;

  function savePosition(pos: number, learned = false) {
    const saved = pendingPosition.current.then(() => api.savePlanPos(item.id, pos, learned, item.examples));
    pendingPosition.current = saved.catch(() => {});
    return saved;
  }

  if (!words.length && !item.finishedAt) {
    return (
      <main className="content">
        <section className="card stack">
          <h1>这批词已下架</h1>
          <p>历史作答会保留。结束本批计划后，可以继续学习新词。</p>
          <button onClick={async () => {
            try {
              await api.finishPlan(item.id);
              location.href = root;
            } catch (err) {
              setError(errorText(err));
            }
          }}>结束本批计划</button>
          {error && <p className="error" role="alert">{error}</p>}
        </section>
      </main>
    );
  }

  return (
    <>
      <main className={phase === "learn" ? "content stack fill" : "content stack"}>
        {phase === "learn" && (
          <Player
            words={words}
            examples={item.examples}
            settings={settings}
            start={start}
            onPos={(pos) => {
              setStart(pos);
              savePosition(pos).catch((err) => setError(errorText(err)));
            }}
            doneLabel="学完了，去测试"
            onExit={async () => {
              await pendingPosition.current;
              location.href = root;
            }}
            onDone={async () => {
              try {
                await savePosition(0, true);
                setStart(0);
                setPlan({ ...plan, item: { ...item, relearning: false } });
                setPhase("pick");
              } catch (err) {
                setError(errorText(err));
              }
            }}
          />
        )}

        {phase === "pick" && (
          <section className="card stack">
            <h1>计划测试</h1>
            <p className="muted">只测这次学的 {words.length} 个词，答错的会放进错题本。</p>
            <ModePicker
              value={mode}
              onChange={(next) => {
                setMode(next);
                savePlanModes(next);
              }}
            />
            <button
              className={styles.wide}
              onClick={() => {
                savePlanModes(mode);
                setOrder(shuffle(words));
                setPhase("test");
              }}
            >
              开始测试
            </button>
            <div className={styles.buttonRow}>
              <button
                className="secondary"
                disabled={saving}
                onClick={async () => {
                  setSaving(true);
                  try {
                    await savePosition(start);
                    setPlan({ ...plan, item: { ...item, relearning: true } });
                    setPhase("learn");
                  } catch (err) {
                    setError(errorText(err));
                  } finally {
                    setSaving(false);
                  }
                }}
              >
                {item.relearning ? "继续学习" : "再学一遍"}
              </button>
              <a className={`${styles.button} secondary`} href={root}>
                回学习主页
              </a>
            </div>
          </section>
        )}

        {phase === "test" && (
          <Quiz
            words={order}
            mode={mode}
            grading="ok"
            examples={item.examples}
            settings={settings}
            exitConfirm="计划测试下次要从头做"
            onExit={() => (location.href = root)}
            onAnswer={(r) => api.answer({ word: r.word.w, kind: "plan", refId: item.id, mode: r.mode, ok: r.ok, rating: 0, answer: r.answer })}
            onDone={async () => {
              try {
                setPlan(await api.finishPlan(item.id));
                setPhase("result");
              } catch (err) {
                setError(errorText(err));
              }
            }}
          />
        )}

        {phase === "result" && (
          <section className="card stack">
            <h1>计划完成</h1>
            <p className={styles.result}>
              {item.correct} / {item.total}
            </p>
            <p className="muted">
              {mode.map((m) => modeNames[m]).join("、")}，答对 {item.correct} 个{item.studySecs > 0 ? `，学习用了 ${durationText(item.studySecs)}` : ""}。这批词已经加进每日复习，之后按遗忘规律再出现。
            </p>
            {plan.missed.length > 0 && (
              <>
                <h1>答错的词（已放进错题本）</h1>
                <WordList words={plan.missed} accent={settings.accent} />
              </>
            )}
            <div className="actions">
              <a className={styles.button} href={root}>
                回首页，开始下一个计划
              </a>
            </div>
          </section>
        )}
        {error && <p className="error">{error}</p>}
      </main>
    </>
  );
}

export function shuffle<T>(list: T[]): T[] {
  const out = [...list];
  for (let i = out.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [out[i], out[j]] = [out[j], out[i]];
  }
  return out;
}
