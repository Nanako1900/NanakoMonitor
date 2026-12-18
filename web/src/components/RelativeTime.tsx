import { useEffect, useRef, useState, type MouseEvent, type PointerEvent } from 'react';
import { formatDateTime, formatRelative } from '../lib/format';
import { useNow } from '../lib/hooks';

const LONG_PRESS_MS = 500;
const TIP_MS = 3000;

/** 相对时间,悬停(title)或触屏长按显示绝对时间。 */
export function RelativeTime({ iso }: { iso: string }) {
  const now = useNow(10_000);
  const [tip, setTip] = useState(false);
  const pressTimer = useRef<number | undefined>(undefined);
  const date = new Date(iso);
  const absolute = formatDateTime(date);

  useEffect(() => {
    if (!tip) return;
    const timer = window.setTimeout(() => setTip(false), TIP_MS);
    return () => window.clearTimeout(timer);
  }, [tip]);
  useEffect(() => () => window.clearTimeout(pressTimer.current), []);

  const cancelPress = () => window.clearTimeout(pressTimer.current);
  function startPress(event: PointerEvent) {
    if (event.pointerType === 'mouse') return;
    cancelPress();
    pressTimer.current = window.setTimeout(() => setTip(true), LONG_PRESS_MS);
  }
  // 时间常在整卡链接里:长按后松手不应触发跳转
  function swallowAfterPress(event: MouseEvent) {
    if (tip) event.preventDefault();
  }

  return (
    <time
      className="relative-time"
      dateTime={iso}
      title={absolute}
      onPointerDown={startPress}
      onPointerUp={cancelPress}
      onPointerCancel={cancelPress}
      onPointerLeave={cancelPress}
      onClick={swallowAfterPress}
      onContextMenu={swallowAfterPress}
    >
      {formatRelative(date, now)}
      {tip && <span className="tip">{absolute}</span>}
    </time>
  );
}
