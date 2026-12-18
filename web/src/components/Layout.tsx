import type { ReactNode } from 'react';

interface LayoutProps {
  /** 顶栏左侧标题 */
  brand: ReactNode;
  /** 顶栏中部导航(公开页不用) */
  nav?: ReactNode;
  /** 顶栏右侧 */
  aside?: ReactNode;
  footer?: ReactNode;
  children: ReactNode;
}

/** 公开页与后台共用的页面框架。 */
export function Layout({ brand, nav, aside, footer, children }: LayoutProps) {
  return (
    <div className="layout">
      <header className="layout-header">
        <div className="layout-inner layout-bar">
          <div className="layout-brand">
            <svg className="brand-mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
              <rect width="24" height="24" rx="6" fill="currentColor" />
              <path
                d="M4 13h4l2.5-6 3.5 10 2-4h4"
                stroke="var(--color-on-primary)"
                strokeWidth="2"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
            {brand}
          </div>
          {nav && <nav className="layout-nav">{nav}</nav>}
          {aside && <div className="layout-aside">{aside}</div>}
        </div>
      </header>
      <main className="layout-inner layout-main">{children}</main>
      {footer && <footer className="layout-inner layout-footer">{footer}</footer>}
    </div>
  );
}
