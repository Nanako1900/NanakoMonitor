// 按 docs/contracts 写的模拟后端,只在 `npm run dev:mock` 和单元测试中使用。
// 后台页面接入时:在 http 路由表里追加 /api/v1/admin/*,用 registerChannel 注册 /api/v1/admin/ws。
import { clearRoutes, handleMockRequest } from './http';
import { registerPublicMocks } from './public';
import { MockWebSocket } from './socket';

const isApi = (url: URL) => url.pathname.startsWith('/api/');

/** 接管 /api/ 下的 fetch 和 WebSocket,其余请求(如 Vite 热更新)不受影响。返回还原函数。 */
export function installMocks() {
  const { fetch: realFetch, WebSocket: RealWebSocket } = globalThis;
  registerPublicMocks();

  globalThis.fetch = (input, init) => {
    const url = new URL(input instanceof Request ? input.url : input, window.location.href);
    return isApi(url) ? handleMockRequest(url, init) : realFetch(input, init);
  };
  globalThis.WebSocket = new Proxy(RealWebSocket, {
    construct(target, args: [string | URL, (string | string[])?]) {
      const url = new URL(args[0], window.location.href);
      return isApi(url) ? new MockWebSocket(url) : new target(...args);
    },
  });

  return () => {
    clearRoutes();
    globalThis.fetch = realFetch;
    globalThis.WebSocket = RealWebSocket;
  };
}
