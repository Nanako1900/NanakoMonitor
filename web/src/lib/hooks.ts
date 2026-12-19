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

function useMediaQuery(query: string) {
  return useSyncExternalStore(
    (listener) => {
      const list = window.matchMedia(query);
      list.addEventListener('change', listener);
      return () => list.removeEventListener('change', listener);
    },
    () => window.matchMedia(query).matches,
  );
}

/** 宽屏(≥ 768px)用表格,窄屏用卡片。 */
export const useIsWide = () => useMediaQuery('(min-width: 768px)');

/** 样式表自己会跟随系统设置,只有画布需要知道颜色变了。返回值变化时重建图表。 */
export function useColorKey() {
  const dark = useMediaQuery('(prefers-color-scheme: dark)');
  const contrast = useMediaQuery('(prefers-contrast: more)');
  return `${dark}-${contrast}`;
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
