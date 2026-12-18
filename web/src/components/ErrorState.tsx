import { Icon } from './Icon';

export function ErrorState({ prefix = '加载失败', message, onRetry }: { prefix?: string; message: string; onRetry: () => void }) {
  return (
    <div className="state" role="alert">
      <Icon name="alert" className="icon--danger" />
      <p>
        {prefix}:{message}
      </p>
      <button type="button" className="button" onClick={onRetry}>
        重试
      </button>
    </div>
  );
}
