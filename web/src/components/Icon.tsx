import type { ReactNode } from 'react';

/** 24×24 线条图标。三种在线状态的轮廓各不相同,不看颜色也能分辨。 */
const ICONS = {
  online: <circle cx="12" cy="12" r="6" fill="currentColor" stroke="none" />,
  offline: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="m9 9 6 6m0-6-6 6" />
    </>
  ),
  pending: <circle cx="12" cy="12" r="7" strokeDasharray="4.4 4.4" />,
  alert: <path d="M12 4 2.8 20h18.4L12 4Zm0 6v4.5m0 2.5v.1" />,
  up: <path d="M12 19V5m-6 6 6-6 6 6" />,
  down: <path d="M12 5v14m-6-6 6 6 6-6" />,
  chevron: <path d="m9 6 6 6-6 6" />,
  check: <path d="m5 12.5 4.5 4.5L19 7.5" />,
  copy: (
    <>
      <rect x="9" y="9" width="11" height="11" rx="2" />
      <path d="M15 9V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h3" />
    </>
  ),
  target: (
    <>
      <circle cx="12" cy="12" r="9" />
      <circle cx="12" cy="12" r="4" />
    </>
  ),
  server: (
    <>
      <rect x="3" y="4" width="18" height="7" rx="2" />
      <rect x="3" y="13" width="18" height="7" rx="2" />
      <path d="M7 7.5h.1M7 16.5h.1" />
    </>
  ),
} satisfies Record<string, ReactNode>;

interface IconProps {
  name: keyof typeof ICONS;
  className?: string;
}

/** 图标都是装饰,含义由旁边的文字或按钮的 aria-label 给出。 */
export function Icon({ name, className = '' }: IconProps) {
  return (
    <svg
      className={`icon ${className}`}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {ICONS[name]}
    </svg>
  );
}
