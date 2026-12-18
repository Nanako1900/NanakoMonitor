import { currentScenario } from './scenario';

interface MockContext {
  params: Record<string, string>;
  query: URLSearchParams;
  body: unknown;
}

export interface MockResult {
  status?: number;
  body?: unknown;
}

export type Handler = (context: MockContext) => MockResult;

const routes: { method: string; pattern: RegExp; handler: Handler }[] = [];

/** path 形如 `/api/v1/public/machines/:machine_id`。 */
export function route(method: string, path: string, handler: Handler) {
  routes.push({ method, pattern: new RegExp(`^${path.replace(/:(\w+)/g, '(?<$1>[^/]+)')}$`), handler });
}

export const clearRoutes = () => {
  routes.length = 0;
};

export const mockError = (
  status: number,
  code: string,
  message: string,
  details?: Record<string, unknown>,
): MockResult => ({ status, body: { error: { code, message, details } } });

export async function handleMockRequest(url: URL, init: RequestInit = {}): Promise<Response> {
  await delay(currentScenario() === 'slow' ? 3000 : 80, init.signal);
  const { status = 200, body } = dispatch(url, init);
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function dispatch(url: URL, { method = 'GET', body }: RequestInit): MockResult {
  // 后台会话照常返回,才能看到各个后台页面自己的错误状态;会话本身出错用 session-error
  const isSession = url.pathname === '/api/v1/admin/session';
  if (currentScenario() === (isSession ? 'session-error' : 'error')) {
    return mockError(500, 'INTERNAL_ERROR', '读取数据失败');
  }
  for (const { method: expected, pattern, handler } of routes) {
    const match = expected === method ? pattern.exec(url.pathname) : null;
    if (!match) continue;
    const params = Object.fromEntries(Object.entries(match.groups ?? {}).map(([k, v]) => [k, decodeURIComponent(v)]));
    return handler({ params, query: url.searchParams, body: typeof body === 'string' ? JSON.parse(body) : undefined });
  }
  return { status: 404, body: null };
}

function delay(ms: number, signal?: AbortSignal | null) {
  return new Promise<void>((resolve, reject) => {
    const abort = () => reject(new DOMException('Aborted', 'AbortError'));
    if (signal?.aborted) return abort();
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener('abort', () => {
      clearTimeout(timer);
      abort();
    });
  });
}
