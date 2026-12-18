const DURATION_MS = 4000;
const MAX_TOASTS = 3;

export interface ToastMessage {
  id: number;
  text: string;
}

let toasts: ToastMessage[] = [];
let nextId = 0;
const listeners = new Set<() => void>();

function set(next: ToastMessage[]) {
  toasts = next;
  listeners.forEach((listener) => listener());
}

export function toast(text: string) {
  const id = nextId++;
  set([...toasts, { id, text }].slice(-MAX_TOASTS));
  window.setTimeout(() => set(toasts.filter((item) => item.id !== id)), DURATION_MS);
}

export const toastStore = {
  getState: () => toasts,
  subscribe(listener: () => void) {
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  },
};
