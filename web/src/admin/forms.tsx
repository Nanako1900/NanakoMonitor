import type { ApiError } from '../api/client';

/** 服务端指明了字段的校验错误,显示在该字段下方。 */
// eslint-disable-next-line react-refresh/only-export-components
export function serverFieldError(error: ApiError | undefined, field: string) {
  return error?.code === 'VALIDATION_ERROR' && error.details?.field === field ? error.message : undefined;
}

interface FormButtonsProps {
  submit: string;
  submitting: string;
  busy: boolean;
  /** 内容没有变化,不需要保存 */
  unchanged?: boolean;
  onCancel: () => void;
}

export function FormButtons({ submit, submitting, busy, unchanged = false, onCancel }: FormButtonsProps) {
  return (
    <>
      <button type="button" className="button button--plain" disabled={busy} onClick={onCancel}>
        取消
      </button>
      <button type="submit" className="button" disabled={busy || unchanged}>
        {busy ? submitting : submit}
      </button>
    </>
  );
}
