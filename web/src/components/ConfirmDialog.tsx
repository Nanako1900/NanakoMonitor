import { useId } from 'react';
import { useAction } from '../lib/hooks';
import { Dialog, FormError } from './Dialog';

interface ConfirmDialogProps {
  title: string;
  body: string;
  confirmLabel: string;
  busyLabel?: string;
  cancelLabel?: string;
  /** 成功后由调用方关闭对话框;抛错时对话框保留并显示原因。 */
  onConfirm: () => Promise<void> | void;
  onCancel: () => void;
}

/** 危险操作的二次确认,初始焦点在"取消"(ui-spec §3.3)。 */
export function ConfirmDialog({
  title,
  body,
  confirmLabel,
  busyLabel = confirmLabel,
  cancelLabel = '取消',
  onConfirm,
  onCancel,
}: ConfirmDialogProps) {
  const bodyId = useId();
  const { busy, error, run } = useAction();
  return (
    <Dialog
      title={title}
      role="alertdialog"
      describedBy={bodyId}
      busy={busy}
      onClose={onCancel}
      footer={
        <>
          <button type="button" className="button button--plain" data-autofocus disabled={busy} onClick={onCancel}>
            {cancelLabel}
          </button>
          <button
            type="button"
            className="button button--danger"
            disabled={busy}
            onClick={() => void run(async () => onConfirm())}
          >
            {busy ? busyLabel : confirmLabel}
          </button>
        </>
      }
    >
      <p id={bodyId}>{body}</p>
      <FormError message={error?.message} />
    </Dialog>
  );
}
