import { useId, useLayoutEffect, useRef, type FormEvent, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react';

interface DialogProps {
  title: string;
  role?: 'dialog' | 'alertdialog';
  describedBy?: string;
  /** 请求进行中,Esc 和点遮罩都不关闭。 */
  busy?: boolean;
  /** Esc、点遮罩时调用。 */
  onClose: () => void;
  /** 传入时内容包在表单里。 */
  onSubmit?: () => void;
  footer: ReactNode;
  children: ReactNode;
}

/**
 * 模态对话框。焦点锁定、背景不可操作、关闭后焦点还原由原生 <dialog> 负责。
 * 初始焦点放在带 data-autofocus 的元素上(值为 select 时全选文字),没有则是第一个可聚焦元素。
 */
export function Dialog({ title, role = 'dialog', describedBy, busy = false, onClose, onSubmit, footer, children }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const pressedBackdrop = useRef(false);
  const titleId = useId();

  useLayoutEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    const target = dialog.querySelector<HTMLElement>('[data-autofocus]');
    target?.focus();
    if (target instanceof HTMLInputElement && target.dataset.autofocus === 'select') target.select();
    return () => dialog.close();
  }, []);

  const requestClose = () => {
    if (!busy) onClose();
  };

  function onKeyDown(event: KeyboardEvent) {
    if (event.key !== 'Escape') return;
    event.preventDefault(); // 否则浏览器会自己关闭对话框
    requestClose();
  }

  // 按下和松开都在遮罩上才算点遮罩,从输入框里拖选文字到外面不算
  function onClick(event: MouseEvent) {
    if (pressedBackdrop.current && event.target === event.currentTarget) requestClose();
  }

  const content = (
    <>
      <h2 id={titleId} className="dialog-title">
        {title}
      </h2>
      <div className="dialog-body">{children}</div>
      <div className="dialog-footer">{footer}</div>
    </>
  );

  return (
    <dialog
      ref={ref}
      className="dialog"
      role={role}
      aria-labelledby={titleId}
      aria-describedby={describedBy}
      onKeyDown={onKeyDown}
      onCancel={(event) => {
        event.preventDefault();
        requestClose();
      }}
      onClose={() => {
        // 是否显示由 React 决定;浏览器强行关闭(如连按返回键)时重新打开
        if (ref.current && !ref.current.open) ref.current.showModal();
      }}
      onPointerDown={(event) => {
        pressedBackdrop.current = event.target === event.currentTarget;
      }}
      onClick={onClick}
    >
      {onSubmit ? (
        <form
          className="dialog-panel"
          noValidate
          autoComplete="off"
          onSubmit={(event: FormEvent) => {
            event.preventDefault();
            if (busy) return;
            onSubmit();
            // 校验没通过时,焦点移到第一个出错的字段
            requestAnimationFrame(() => ref.current?.querySelector<HTMLElement>('[aria-invalid=true]')?.focus());
          }}
        >
          {content}
        </form>
      ) : (
        <div className="dialog-panel">{content}</div>
      )}
    </dialog>
  );
}

export function FormError({ message }: { message?: string }) {
  return (
    <div role="alert" className="form-error">
      {message}
    </div>
  );
}
