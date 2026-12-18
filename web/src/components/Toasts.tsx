import { useSyncExternalStore } from 'react';
import { toastStore } from '../lib/toast';

export function Toasts() {
  const toasts = useSyncExternalStore(toastStore.subscribe, toastStore.getState);
  return (
    <div className="toasts" aria-live="polite">
      {toasts.map((toast) => (
        <p key={toast.id} className="toast">
          {toast.text}
        </p>
      ))}
    </div>
  );
}
