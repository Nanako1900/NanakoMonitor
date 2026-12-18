export function LiveBanner({ disconnected }: { disconnected: boolean }) {
  return (
    <div role="status">{disconnected && <p className="banner">实时连接已断开,正在重连…</p>}</div>
  );
}
