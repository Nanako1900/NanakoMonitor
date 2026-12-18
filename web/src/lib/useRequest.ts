import { useCallback, useEffect, useState } from 'react';
import type { ApiError } from '../api/client';

export interface RequestState<T> {
  data?: T;
  error?: ApiError;
  /** 首次加载、切换条件或重试时为 true;静默轮询不算。 */
  loading: boolean;
}

/**
 * load 变化时重新请求并取消上一次;旧数据保留到新结果返回。
 * load 需要用 useCallback 保持稳定。pollMs 只在页面可见时静默刷新。
 */
export function useRequest<T>(load: (signal: AbortSignal) => Promise<T>, pollMs?: number) {
  const [state, setState] = useState<RequestState<T>>({ loading: true });
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    let busy = false;
    let startedAt = 0;

    function run(silent: boolean) {
      busy = true;
      startedAt = Date.now();
      if (!silent) setState(({ data }) => ({ data, loading: true }));
      load(signal)
        .then(
          (data) => {
            if (!signal.aborted) setState({ data, loading: false });
          },
          (error: ApiError) => {
            if (!signal.aborted && !silent) setState({ error, loading: false });
          },
        )
        .finally(() => {
          busy = false;
        });
    }

    run(false);
    if (!pollMs) return () => controller.abort();

    const poll = () => {
      if (!busy && document.visibilityState === 'visible') run(true);
    };
    const onVisible = () => {
      if (Date.now() - startedAt >= pollMs) poll();
    };
    const timer = window.setInterval(poll, pollMs);
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [load, pollMs, attempt]);

  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { ...state, retry };
}
