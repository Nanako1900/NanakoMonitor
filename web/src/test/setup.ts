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
vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));

// jsdom 没有实现 <dialog> 的打开和关闭,这里只模拟 open 属性
HTMLDialogElement.prototype.showModal = function () {
  this.open = true;
};
HTMLDialogElement.prototype.close = function () {
  this.open = false;
};
