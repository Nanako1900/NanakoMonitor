import { ADMIN_WS_PATH, adminApi } from '../api/admin';
import { redirectToLogin } from '../api/adminAccess';
import type { AdminMachine } from '../api/types';
import { createLiveStore } from './liveStore';

const SESSION_EXPIRED = 4401;
const MAX_REJECTED = 3;

let rejected = 0;

export const adminLive = createLiveStore<AdminMachine>(ADMIN_WS_PATH, {
  async shouldRetry({ code, opened }) {
    if (code === SESSION_EXPIRED) return redirectToLogin();
    if (opened) {
      rejected = 0;
      return true;
    }
    // 握手失败时浏览器拿不到状态码,先确认会话;401 / 403 由 adminApi 处理
    try {
      await adminApi.getSession();
    } catch {
      rejected = 0;
      return true;
    }
    rejected += 1;
    if (rejected < MAX_REJECTED) return true;
    rejected = 0; // 会话正常却连续握手失败:来源与 PUBLIC_URL 不一致
    return false;
  },
});
