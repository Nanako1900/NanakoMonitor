import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import './styles.css';

const rootElement = document.getElementById('root');
if (!rootElement) {
  throw new Error('Missing #root element');
}

async function start(container: HTMLElement) {
  // 模拟数据只在 `npm run dev:mock` 下启用;DEV 在任何构建中都是 false,整个分支会被移除
  if (import.meta.env.DEV && import.meta.env.MODE === 'mock') {
    const { installMocks } = await import('./mocks');
    installMocks();
  }
  createRoot(container).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}

void start(rootElement);
