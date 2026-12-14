import { useEffect } from "react";
import { api } from "../api";
import { isAutoPlaying, lastSpokenAt } from "../speech";

// 一直没碰屏幕、也没在朗读这么久，就当人走开了，不再计时（毫秒）。
const idleAfter = 3 * 60_000;
// 攒够这么多秒报一次；退出、未自动播放切到后台、关掉页面时也把攒下的报上去。
const flushEvery = 30;
// 单次定时器增量上限（秒），避免系统休眠唤醒把休眠时间误算进去。
const maxStepSecs = 10;

// 记学习时长：active 为真时，页面在前台（三分钟内碰过屏幕或在朗读），或切到后台但正在自动学习的时间都算；
// 退出学习、关闭页面、或未开启自动学习时切到后台就停下，回来接着算。时间记在这个学习计划上（再学一遍、错题学习也算）。
export function useStudyTimer(planId: number | undefined, active: boolean) {
  useEffect(() => {
    if (!planId || !active) return;
    let acc = 0;
    let lastInput = performance.now();
    let lastTick = lastInput;
    const flush = () => {
      const whole = Math.floor(acc);
      if (whole > 0) {
        acc -= whole;
        api.studyTime(planId, Math.min(300, whole)).catch(() => {});
      }
    };
    const onInput = () => (lastInput = performance.now());
    const tick = window.setInterval(() => {
      const now = performance.now();
      const dt = Math.min(maxStepSecs, Math.max(0, (now - lastTick) / 1000));
      lastTick = now;
      const auto = isAutoPlaying();
      if (document.hidden && !auto) return;
      if (!auto && now - Math.max(lastInput, lastSpokenAt) > idleAfter) return;
      acc += dt;
      if (acc >= flushEvery) flush();
    }, 1000);
    const onVisibilityChange = () => {
      if (document.hidden) {
        if (!isAutoPlaying()) flush();
      } else {
        lastTick = performance.now();
      }
    };
    window.addEventListener("pointerdown", onInput, true);
    window.addEventListener("keydown", onInput, true);
    document.addEventListener("visibilitychange", onVisibilityChange);
    window.addEventListener("pagehide", flush);
    return () => {
      clearInterval(tick);
      window.removeEventListener("pointerdown", onInput, true);
      window.removeEventListener("keydown", onInput, true);
      document.removeEventListener("visibilitychange", onVisibilityChange);
      window.removeEventListener("pagehide", flush);
      flush();
    };
  }, [planId, active]);
}
