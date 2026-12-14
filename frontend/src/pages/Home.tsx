import { useEffect, useState } from "react";
import { api, errorText, orderNames, planSpan, type Home as HomeData } from "../api";
import { root } from "../components/Nav";
import Icon from "../components/Icon";
import deckStyles from "./LearningGuide.module.css";
import styles from "./pages.module.css";

// 首页：学习计划（继续或新建）、今天的复习、统计和其他页面的入口。
// 新计划学几个词、每个词几条例句、从第几个词开始都在设置里改，这里只显示下一个计划会是什么样。
// 数据来源和许可证写在 backend/deck/NOTICE.md，页面上不显示。
export default function Home() {
  const [data, setData] = useState<HomeData>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    api
      .home()
      .then(setData)
      .catch((err) => setError(errorText(err)));
  }, []);

  useEffect(() => {
    // “稍后再选”仅跳过这次首页导航，避免浏览器会话影响其他账号。
    if (data?.showGuide && !new URLSearchParams(location.search).has("later")) {
      location.replace(root + "learning/?guide");
    }
  }, [data]);

  // 按设置建计划：设置里指定了从第几个开始就用它，否则从学习顺序里第一个没学过的词开始。
  async function create() {
    setBusy(true);
    setError("");
    try {
      await api.createPlan({ keepCurrent: true });
      location.href = root + "study/";
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }

  if (!data) {
    return (
      <>
        <main className="content">{error ? <p className="error">{error}</p> : <p className="muted">加载中…</p>}</main>
      </>
    );
  }
  const { plan, stats, deck, settings } = data;
  const nextFrom = settings.startN || data.nextN;
  const finished = !plan && nextFrom > deck.total;

  return (
    <>
      <main className="content stack">
        <section className={styles.stats}>
          <Stat label="累计已学" value={stats.learned} />
          <Stat label="今天待复习" value={stats.due} />
          <Stat label="错题本" value={stats.wrong} />
          <Stat label="连续天数" value={stats.streak} />
        </section>

        <section className="card stack">
          <h1>学习计划</h1>
          {data.showGuide && (
            <div className="actions">
              <a className={styles.button} href={root + "learning/?guide"}>开始新手指引</a>
              <a className={styles.button + " secondary"} href={root + "learning/?guide&choose"}>我自己选词库</a>
            </div>
          )}
          <a href={root + (data.showGuide ? "learning/?guide&choose" : "learning/")} className={`${styles.record} ${deckStyles.entry}`}>
            <span className={styles.recordIcon}><Icon name="book" size={22} /></span>
            <span className={deckStyles.entryMain}>
              <strong>{deck.name}</strong>
              <small>已学 {deck.learned} / {deck.total} 词</small>
              <span className={deckStyles.entryProgress} aria-hidden="true">
                <span style={{ width: `${(100 * deck.learned) / deck.total}%` }} />
              </span>
            </span>
            <span className={deckStyles.entryAction}>切换词库 <Icon name="next" size={16} /></span>
          </a>
          {plan ? (
            <>
              <p>
                正在学 {planSpan(plan)} 这 {plan.words.length} 个词，{settings.examples > 0 ? `每个词最多 ${settings.examples} 条例句` : "不学例句"}
                {plan.learnedAt ? "，已学完，还差计划测试" : ""}。
              </p>
              <div className="actions">
                <a className={styles.button} href={root + "study/"}>
                  {plan.learnedAt ? "去做计划测试" : plan.pos > 0 ? "继续学习" : "开始学习"}
                </a>
                {/* 学完了还没测完：可以把这批词从头完整地再学一遍，一遍不一定记得住。 */}
                {plan.learnedAt && (
                  <a className={`${styles.button} secondary`} href={root + "study/?again"}>
                    {plan.relearning ? "继续学习" : "再学一遍"}
                  </a>
                )}
              </div>
            </>
          ) : finished ? (
            <p>词库已经学完了。可以在设置里指定从第几个词重新开始。</p>
          ) : (
            <>
              <p>
                下一个计划：{orderNames[settings.order].replace(/（.*）/, "")}，从{settings.startN ? `第 ${settings.startN} 个词` : ` ${data.nextWord} `}开始，学 {settings.planWords} 个，{settings.examples > 0 ? `每个词最多 ${settings.examples} 条例句` : "不学例句"}。
              </p>
              <div className="actions">
                <button className={styles.wide} onClick={create} disabled={busy}>
                  开始新计划
                </button>
                {/* 上一个计划测试做完了、有答错的词：只学这些错题。 */}
                {data.lastPlan && data.lastPlan.missed > 0 && (
                  <a className={`${styles.button} ${styles.wide} secondary`} href={`${root}relearn/?plan=${data.lastPlan.id}&wrong&home`}>
                    错题学习（{data.lastPlan.missed} 个）
                  </a>
                )}
              </div>
            </>
          )}
          {error && <p className="error">{error}</p>}
        </section>

        <section className="card stack">
          <h1>每日复习</h1>
          <p className="muted">学过的词按遗忘规律安排复习，每天做完今天到期的就行。</p>
          <div className="actions">
            {stats.due > 0 ? (
              <a className={styles.button} href={root + "review/"}>
                开始复习（{stats.due} 个）
              </a>
            ) : (
              <span className="muted">今天没有要复习的词。</span>
            )}
          </div>
        </section>

        {/* 手机底部的标签栏里没有“已学习”，首页给它留一个入口；宽屏顶部导航里都有，不显示。 */}
        <nav className={styles.links}>
          <a href={root + "history/"}>已学习</a>
        </nav>
      </main>
    </>
  );
}

function Stat({ label, value }: { label: string; value: number }) {
  return (
    <div className={styles.stat}>
      <span className={styles.statValue}>{value}</span>
      <span className="muted">{label}</span>
    </div>
  );
}
