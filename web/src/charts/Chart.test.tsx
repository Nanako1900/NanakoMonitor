import { act, cleanup, render } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import uPlot from 'uplot';
import { Chart } from './Chart';
import type { ChartModel, ChartSeries } from './series';

const plots: { seriesCount: number; setData: ReturnType<typeof vi.fn>; destroy: ReturnType<typeof vi.fn> }[] = [];

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const series = (label: string): ChartSeries => ({ label, color: 1, stroke: 'solid', values: [1, 2], text: () => '' });
const model = (labels: string[]): ChartModel => ({
  metric: 'cpu',
  title: 'CPU 使用率',
  label: 'CPU 使用率',
  window: { range: '1h', from: 0, to: 60, step: 30 },
  yKind: 'percent',
  timestamps: [0, 30],
  series: labels.map(series),
});

/** 让图表实例真正创建出来,并记录在 plots 里。 */
function stubPlots() {
  plots.length = 0;
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      constructor(private callback: (entries: { isIntersecting: boolean }[]) => void) {}
      observe() {
        this.callback([{ isIntersecting: true }]);
      }
      disconnect() {}
    },
  );
  vi.mocked(uPlot).mockImplementation(function (options: uPlot.Options) {
    const plot = {
      seriesCount: options.series.length - 1,
      setData: vi.fn(),
      destroy: vi.fn(),
      over: document.createElement('div'),
    };
    plots.push(plot);
    return plot as unknown as uPlot;
  } as never);
}

it('序列个数变化时重建图表,不把新数据塞给旧实例;个数不变时只更新数据', () => {
  stubPlots();
  const { rerender } = render(<Chart model={model(['CPU', '峰值'])} refreshing={false} />);
  expect(plots).toHaveLength(1);
  rerender(<Chart model={model(['CPU', '峰值'])} refreshing={false} />);
  expect(plots).toHaveLength(1);
  expect(plots[0].setData).toHaveBeenCalledTimes(1);

  rerender(<Chart model={model(['CPU'])} refreshing={false} />);
  expect(plots.map((p) => p.seriesCount)).toEqual([2, 1]);
  expect(plots[0].setData).toHaveBeenCalledTimes(1);
  expect(plots[0].destroy).toHaveBeenCalled();
});

it('系统切换深浅主题时重建图表,换上新主题的颜色', () => {
  stubPlots();
  let dark = false;
  const listeners = new Set<() => void>();
  vi.stubGlobal('matchMedia', () => ({
    matches: dark,
    addEventListener: (_: string, listener: () => void) => listeners.add(listener),
    removeEventListener: (_: string, listener: () => void) => listeners.delete(listener),
  }));

  render(<Chart model={model(['CPU'])} refreshing={false} />);
  expect(plots).toHaveLength(1);
  act(() => {
    dark = true;
    listeners.forEach((listener) => listener());
  });
  expect(plots).toHaveLength(2);
  expect(plots[0].destroy).toHaveBeenCalled();
});

it('颜色取自图表所在的元素,每张图用自己指标的颜色', () => {
  stubPlots();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  // jsdom 不支持自定义属性继承,只能检查颜色是从哪个元素读的
  const read = vi.spyOn(window, 'getComputedStyle');
  render(<Chart model={{ ...model(['内存']), metric: 'mem' }} refreshing={false} />);
  expect(read.mock.lastCall![0].closest('[data-metric]')!.getAttribute('data-metric')).toBe('mem');
  read.mockRestore();
});

it('ping 图在曲线下面垫一条同样数据的底色描边,其他图没有;图例不受影响', () => {
  stubPlots();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  const colors: Record<string, string> = { '--color-surface': '#fff', '--chart-1': '#5b5bd6' };
  const read = vi
    .spyOn(window, 'getComputedStyle')
    .mockReturnValue({ getPropertyValue: (name: string) => colors[name] ?? '' } as CSSStyleDeclaration);

  const { container } = render(<Chart model={{ ...model(['平均']), lossRate: [30, 60] }} refreshing={false} />);
  const [options, data] = vi.mocked(uPlot).mock.lastCall!;
  const [, outline, line] = options.series;
  expect(options.series).toHaveLength(3);
  expect([outline.stroke, line.stroke]).toEqual(['#fff', '#5b5bd6']);
  expect(outline.width! - line.width!).toBe(4);
  expect(data).toEqual([[0, 30], [1, 2], [1, 2]]);
  expect(container.querySelectorAll('.chart-key')).toHaveLength(1);

  render(<Chart model={model(['CPU'])} refreshing={false} />);
  expect(vi.mocked(uPlot).mock.lastCall![0].series).toHaveLength(2);
  read.mockRestore();
});
