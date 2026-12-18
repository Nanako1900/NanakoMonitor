import { useCallback, useEffect, type ReactNode } from 'react';
import { adminApi, ORIGIN_MISMATCH_HINT } from '../api/admin';
import { accessState, resetAccess, setLeaving, useAccess } from '../api/adminAccess';
import { ApiError } from '../api/client';
import type { AdminSessionResponse } from '../api/types';
import { Avatar } from '../components/Avatar';
import { ErrorState } from '../components/ErrorState';
import { Layout } from '../components/Layout';
import { LiveBanner } from '../components/LiveBanner';
import { Menu } from '../components/Menu';
import { Toasts } from '../components/Toasts';
import { useIsWide } from '../lib/hooks';
import { leaveTo } from '../lib/leave';
import { Link, useLocation } from '../lib/router';
import { toast } from '../lib/toast';
import { useRequest } from '../lib/useRequest';
import { adminLive } from '../live/adminLive';
import { useLive } from '../live/liveStore';

const BRAND = 'NanakoMonitor 管理后台';

/** 后台框架:先确认会话再渲染页面,后台页面之间共用同一条实时连接(ui-spec §7)。 */
export function AdminArea({ children }: { children: ReactNode }) {
  const loadSession = useCallback((signal: AbortSignal) => adminApi.getSession(signal), []);
  const { data: session, error, retry } = useRequest(loadSession);
  const { forbidden } = useAccess();
  const ready = !!session && !forbidden;

  useEffect(() => {
    resetAccess();
    // 退出后按"后退"可能恢复内存里的旧页面:重新加载,由服务端的登录守卫决定能不能看
    const onPageShow = (event: PageTransitionEvent) => {
      if (event.persisted) window.location.reload();
    };
    window.addEventListener('pageshow', onPageShow);
    return () => window.removeEventListener('pageshow', onPageShow);
  }, []);

  useEffect(() => {
    if (!ready) return;
    adminLive.start();
    return () => adminLive.stop();
  }, [ready]);

  if (forbidden) {
    return (
      <Layout brand={BRAND}>
        <div className="state">
          <h1>无权限</h1>
          <p>当前账号已不在管理员白名单中。</p>
          <a className="hit" href="/">
            返回公开首页
          </a>
        </div>
      </Layout>
    );
  }
  if (!session) {
    return (
      <Layout brand={BRAND} aside={!error && <div className="skeleton skeleton-account" />}>
        {error ? (
          <ErrorState message={error.message} onRetry={retry} />
        ) : (
          <div className="state" aria-busy="true" aria-label="加载中">
            <span className="spinner" />
          </div>
        )}
      </Layout>
    );
  }
  return (
    <Layout
      brand={BRAND}
      nav={<AdminNav />}
      aside={<Account session={session} />}
      footer={<span className="muted small">面板版本 {session.panel_version}</span>}
    >
      <AdminLiveBanner />
      {children}
      <Toasts />
    </Layout>
  );
}

function AdminLiveBanner() {
  const disconnected = useLive(adminLive, (s) => s.disconnected);
  const rejected = useLive(adminLive, (s) => s.rejected);
  return (
    <LiveBanner
      disconnected={disconnected}
      rejectedReason={rejected ? ORIGIN_MISMATCH_HINT : undefined}
      onRetry={adminLive.retry}
    />
  );
}

function AdminNav() {
  const { pathname } = useLocation();
  const onTargets = pathname.startsWith('/admin/targets');
  return (
    <>
      <Link href="/admin" aria-current={onTargets ? undefined : 'page'}>
        机器
      </Link>
      <Link href="/admin/targets" aria-current={onTargets ? 'page' : undefined}>
        目标
      </Link>
      <a href="/" target="_blank" rel="noreferrer">
        公开页面 ↗
      </a>
    </>
  );
}

function Account({ session: { name, picture } }: { session: AdminSessionResponse }) {
  const { leaving } = useAccess();
  const avatar = <Avatar key={picture} name={name} picture={picture} />;
  if (!useIsWide()) {
    return leaving ? (
      <span className="muted">退出中…</span>
    ) : (
      <Menu
        label="账号"
        trigger={avatar}
        heading={name}
        items={[{ label: '退出', onSelect: () => void logout() }]}
      />
    );
  }
  return (
    <div className="account">
      {avatar}
      <span className="account-name" title={name}>
        {name}
      </span>
      <button type="button" className="button button--plain" disabled={leaving} onClick={() => void logout()}>
        {leaving ? '退出中…' : '退出'}
      </button>
    </div>
  );
}

async function logout() {
  if (accessState().leaving) return;
  setLeaving(true);
  adminLive.pause();
  try {
    await adminApi.logout();
  } catch (error) {
    const { code, message } = error as ApiError;
    if (code !== 'UNAUTHORIZED') {
      setLeaving(false);
      if (accessState().forbidden) return; // 页面已换成"无权限",重连只会一直被拒绝
      adminLive.start();
      toast(`退出失败:${message}`);
      return;
    }
  }
  leaveTo('/');
}
