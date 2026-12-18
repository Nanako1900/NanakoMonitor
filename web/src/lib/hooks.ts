import { useCallback, useEffect, useState, useSyncExternalStore, type RefObject } from 'react';
import type { ApiError } from '../api/client';

export function useNow(intervalMs: number) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), intervalMs);
    return () => window.clearInterval(timer);
  }, [intervalMs]);
  return now;
}

export function useTitle(title?: string) {
  useEffect(() => {
    document.title = title ? `${title} - NanakoMonitor` : 'NanakoMonitor';
  }, [title]);
}

/** 元素进入视口附近后变为 true,之后不再变回。 */
export function useNearViewport(ref: RefObject<Element | null>) {
  const [near, setNear] = useState(false);
  useEffect(() => {
    if (!ref.current) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (!entries.some((entry) => entry.isIntersecting)) return;
        setNear(true);
        observer.disconnect();
      },
      { rootMargin: '300px' },
    );
    observer.observe(ref.current);
    return () => observer.disconnect();
  }, [ref]);
  return near;
}

const wideQuery = () => window.matchMedia('(min-width: 768px)');

/** 宽屏(≥ 768px)用表格,窄屏用卡片。 */
export function useIsWide() {
  return useSyncExternalStore(
    (listener) => {
      const query = wideQuery();
      query.addEventListener('change', listener);
      return () => query.removeEventListener('change', listener);
    },
    () => wideQuery().matches,
  );
}

/** 执行一次写操作,记录进行中和失败状态。 */
export function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError>();
  const run = useCallback(async (action: () => Promise<void>) => {
    setBusy(true);
    setError(undefined);
    try {
      await action();
    } catch (cause) {
      setError(cause as ApiError);
    } finally {
      setBusy(false);
    }
  }, []);
  return { busy, error, run };
}
