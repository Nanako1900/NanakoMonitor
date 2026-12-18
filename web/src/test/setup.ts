import { vi } from 'vitest';

// jsdom 没有画布和视口,图表实例不在单元测试里创建
vi.mock('uplot', () => ({ default: vi.fn() }));
vi.stubGlobal(
  'IntersectionObserver',
  class {
    observe() {}
    disconnect() {}
  },
);
vi.stubGlobal('scrollTo', () => {});
