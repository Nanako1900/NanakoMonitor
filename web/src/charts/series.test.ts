import { describe, expect, it } from 'vitest';
import type { PingColumnarSeries } from '../api/types';
import { isolatedPoints, lossRuns } from './plot';
import { lossLevel, pingChart, withGaps } from './series';

describe('withGaps', () => {
  it('相邻点超过 1.5 个步长时插入空点,刚好 1.5 个步长时不插', () => {
    const { timestamps, columns } = withGaps([0, 30, 75, 300], { v: [1, 2, 3, 4] }, 30);
    expect(timestamps).toEqual([0, 30, 75, 105, 270, 300]);
    expect(columns.v).toEqual([1, 2, 3, null, null, 4]);
  });

  it('只缺一个点时只插一个空点', () => {
    expect(withGaps([0, 60], { v: [1, 2] }, 30)).toEqual({ timestamps: [0, 30, 60], columns: { v: [1, null, 2] } });
  });
});

describe('丢包着色', () => {
  it('按规格分档', () => {
    expect([null, 0, 0.1, 4.9, 5, 19.9, 20, 49.9, 50, 99.9, 100].map(lossLevel)).toEqual([
      0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5,
    ]);
  });

  it('相邻同档合并,没有数据的时段不着色,超出右边界的部分截掉', () => {
    const toX = (ts: number) => ts / 6; // 每步 10 像素
    expect(lossRuns([0, 60, 120, 240], [100, 100, 10, 10], 60, 45, toX)).toEqual([
      { x: 0, width: 20, level: 5 },
      { x: 20, width: 10, level: 2 },
      { x: 40, width: 5, level: 2 },
    ]);
  });

  it('多个点落在同一像素时取最高档,不会消失', () => {
    const toX = (ts: number) => ts / 600; // 每步 0.1 像素
    expect(lossRuns([0, 60, 120], [0, 100, 1], 60, 10, toX)).toEqual([{ x: 0, width: 1, level: 5 }]);
  });
});

it('两侧都是空值的点单独画出来', () => {
  expect(isolatedPoints([1, null, 2, null, 3, 4, null, 5])).toEqual([0, 2, 7]);
});

describe('pingChart', () => {
  const window = { range: '1h', from: 0, to: 3600, step: 60 } as const;
  const target = (series: PingColumnarSeries) =>
    ({ target_id: 't', name: '北京电信', type: 'icmp', sort_order: 1, series }) as const;

  it('汇总跳过空延迟,丢包按总数计算;100% 丢包的点延迟为空', () => {
    const model = pingChart(
      target({
        timestamps: [0, 60],
        sent_count: [60, 60],
        loss_count: [0, 60],
        loss_rate: [0, 100],
        min_rtt_ms: [28.14, null],
        avg_rtt_ms: [31.62, null],
        max_rtt_ms: [47.9, null],
        jitter_ms: [2.45, null],
      }),
      window,
    );
    expect(model.label).toBe('北京电信 延迟,最近 1 小时,平均 31.6 ms,丢包 50.0%');
    expect(model.series[0].text(1)).toBe('—');
    expect(model.extras!.map((e) => e.text(1))).toEqual(['—', '—', '—', '60/60(100.0%)']);
  });

  it('没有探测记录时 series 为空数组', () => {
    const empty = {
      timestamps: [],
      sent_count: [],
      loss_count: [],
      loss_rate: [],
      min_rtt_ms: [],
      avg_rtt_ms: [],
      max_rtt_ms: [],
      jitter_ms: [],
    };
    expect(pingChart(target(empty), window)).toMatchObject({
      timestamps: [],
      label: '北京电信 延迟,最近 1 小时,暂无数据',
    });
  });
});
