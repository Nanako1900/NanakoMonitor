import { currentScenario } from './scenario';

/** 建连后调用;返回断开时的清理函数。 */
type Channel = (socket: MockWebSocket) => () => void;

const channels = new Map<string, Channel>();
export const registerChannel = (path: string, channel: Channel) => channels.set(path, channel);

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
    setTimeout(() => this.open(channels.get(url.pathname)), 50);
  }

  private open(channel?: Channel) {
    if (this.readyState !== 0) return;
    const down = currentScenario() === 'ws-down';
    const elapsed = Date.now() - loadedAt;
    if (!channel || currentScenario() === 'error' || (down && elapsed > WS_DOWN_AFTER && elapsed < WS_DOWN_UNTIL)) {
      this.close(1006);
      return;
    }
    this.readyState = 1;
    this.dispatchEvent(new Event('open'));
    this.cleanup = channel(this);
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
