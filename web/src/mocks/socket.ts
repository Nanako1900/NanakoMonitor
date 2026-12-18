import { currentScenario } from './scenario';

/** 建连后调用;返回断开时的清理函数。 */
type Channel = (socket: MockWebSocket) => () => void;

interface Endpoint {
  channel: Channel;
  /** 返回 false 时握手失败 */
  accepts: () => boolean;
}

const endpoints = new Map<string, Endpoint>();
export const registerChannel = (path: string, channel: Channel, accepts = () => true) =>
  endpoints.set(path, { channel, accepts });

const WS_DOWN_AFTER = 3000;
const WS_DOWN_UNTIL = 18_000;
const loadedAt = Date.now();

export class MockWebSocket extends EventTarget {
  readyState: number = 0;
  onopen: ((event: Event) => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onclose: ((event: CloseEvent) => void) | null = null;
  onerror: ((event: Event) => void) | null = null;
  private cleanup: (() => void) | undefined;

  constructor(url: URL) {
    super();
    for (const type of ['open', 'message', 'close', 'error'] as const) {
      this.addEventListener(type, (event) => (this[`on${type}`] as ((e: Event) => void) | null)?.(event));
    }
    setTimeout(() => this.open(endpoints.get(url.pathname)), 50);
  }

  private open(endpoint?: Endpoint) {
    if (this.readyState !== 0) return;
    const down = currentScenario() === 'ws-down';
    const elapsed = Date.now() - loadedAt;
    const unreachable = currentScenario() === 'error' || (down && elapsed > WS_DOWN_AFTER && elapsed < WS_DOWN_UNTIL);
    if (unreachable || !endpoint?.accepts()) {
      this.close(1006);
      return;
    }
    this.readyState = 1;
    this.dispatchEvent(new Event('open'));
    this.cleanup = endpoint.channel(this);
    if (down && elapsed <= WS_DOWN_AFTER) setTimeout(() => this.close(1006), WS_DOWN_AFTER - elapsed);
  }

  /** 模拟服务端推送一帧(browser-ws-protocol.md §2 的信封)。 */
  push(type: string, data: unknown) {
    if (this.readyState !== 1) return;
    const frame = JSON.stringify({ type, ts: new Date().toISOString(), data });
    this.dispatchEvent(new MessageEvent('message', { data: frame }));
  }

  send() {}

  close(code = 1000) {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.cleanup?.();
    this.dispatchEvent(new CloseEvent('close', { code }));
  }
}
