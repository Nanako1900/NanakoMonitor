import { Icon } from './Icon';

interface LiveBannerProps {
  disconnected: boolean;
  /** 已停止自动重连的原因(仅后台) */
  rejectedReason?: string;
  onRetry?: () => void;
}

export function LiveBanner({ disconnected, rejectedReason, onRetry }: LiveBannerProps) {
  return (
    <div role="status">
      {rejectedReason ? (
        <div className="banner banner--action">
          <Icon name="alert" className="icon--warning" />
          <p>实时连接失败:{rejectedReason}</p>
          <button type="button" className="button button--plain" onClick={onRetry}>
            重试
          </button>
        </div>
      ) : (
        disconnected && (
          <div className="banner">
            <Icon name="alert" className="icon--warning" />
            <p>实时连接已断开,正在重连…</p>
          </div>
        )
      )}
    </div>
  );
}
