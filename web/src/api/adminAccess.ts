import { useSyncExternalStore } from 'react';
import { leaveTo } from '../lib/leave';

interface AccessState {
  /** 账号已不在管理员白名单中,后台整体换成"无权限"。 */
  forbidden: boolean;
  /** 正在退出:期间的 401 不跳转登录(ui-spec §7.2)。 */
  leaving: boolean;
}

let state: AccessState = { forbidden: false, leaving: false };
const listeners = new Set<() => void>();

function setState(patch: Partial<AccessState>) {
  state = { ...state, ...patch };
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export const accessState = () => state;
export const forbidAccess = () => setState({ forbidden: true });
export const setLeaving = (leaving: boolean) => setState({ leaving });
export const resetAccess = () => setState({ forbidden: false, leaving: false });
export const useAccess = () => useSyncExternalStore(subscribe, accessState);

/** 整页跳转到登录,登录后回到当前页面。返回的 Promise 不会结束,免得离开前闪出错误提示。 */
export function redirectToLogin() {
  const here = window.location.pathname + window.location.search;
  leaveTo(`/auth/login?return_to=${encodeURIComponent(here)}`);
  return new Promise<never>(() => {});
}
