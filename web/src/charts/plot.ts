import type uPlot from 'uplot';
import { formatClock, formatCount, formatMonthDay, formatYearMonth } from '../lib/format';
import { lossLevel, type ChartModel, type ChartSeries, type YKind } from './series';

const MINUTE = 60;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const MONTH = 30 * DAY; // uPlot 用它表示"按自然月"

/** 绘图区下方 X 轴的高度,与 styles.css 中 .chart-plot 的高度计算一致。 */
const X_AXIS_HEIGHT = 28;

const CLOCK_INCRS = [5, 10, 15, 30].map((n) => n * MINUTE).concat([1, 2, 3, 4, 6, 12].map((n) => n * HOUR));
const X_AXES = {
  '1h': { incrs: CLOCK_INCRS, format: formatClock },
  '6h': { incrs: CLOCK_INCRS, format: formatClock },
  '24h': { incrs: CLOCK_INCRS, format: formatClock },
  '7d': { incrs: [1, 2].map((n) => n * DAY), format: formatMonthDay },
  '30d': { incrs: [1, 2, 5, 10].map((n) => n * DAY), format: formatMonthDay },
  '1y': { incrs: [1, 2, 3, 4, 6].map((n) => n * MONTH), format: formatYearMonth },
};

// 1024 进制下的整齐刻度:1、2、4 … 512 × 1024^n
const RATE_INCRS = Array.from({ length: 5 }, (_, power) =>
  Array.from({ length: 10 }, (_, shift) => 2 ** shift * 1024 ** power),
).flat();
const COUNT_INCRS = Array.from({ length: 8 }, (_, power) => [1, 2, 5].map((n) => n * 10 ** power)).flat();

const trim = (value: number, digits: number) => String(Number(value.toFixed(digits)));

function rateTick(value: number) {
  const power = value < 1 ? 0 : Math.min(4, Math.floor(Math.log2(value) / 10));
  return `${trim(value / 1024 ** power, 1)} ${['B', 'KiB', 'MiB', 'GiB', 'TiB'][power]}/s`;
}

const Y_AXES: Record<YKind, { size: number; tick: (value: number) => string; incrs?: number[]; minMax: number }> = {
  percent: { size: 48, tick: (v) => `${v}%`, minMax: 100 },
  rate: { size: 76, tick: rateTick, incrs: RATE_INCRS, minMax: 1024 },
  ms: { size: 60, tick: (v) => `${trim(v, 2)} ms`, minMax: 1 },
  load: { size: 48, tick: (v) => trim(v, 2), minMax: 0.1 },
  count: { size: 48, tick: formatCount, incrs: COUNT_INCRS, minMax: 5 },
};

/**
 * 每个像素列取覆盖它的最高丢包等级,返回连续色块。
 * 一年有 8760 个点,逐点画半透明矩形会互相叠加,或因不足一像素而消失。
 */
export function lossRuns(
  timestamps: number[],
  lossRate: (number | null)[],
  step: number,
  width: number,
  toX: (ts: number) => number,
) {
  const levels = new Uint8Array(Math.max(0, Math.ceil(width)));
  timestamps.forEach((ts, i) => {
    const level = lossLevel(lossRate[i]);
    if (!level) return;
    const start = Math.max(0, Math.round(toX(ts)));
    const end = Math.min(levels.length, Math.max(start + 1, Math.round(toX(ts + step))));
    for (let x = start; x < end; x += 1) levels[x] = Math.max(levels[x], level);
  });
  const runs: { x: number; width: number; level: number }[] = [];
  levels.forEach((level, x) => {
    const last = runs[runs.length - 1];
    if (last && last.level === level && last.x + last.width === x) last.width += 1;
    else if (level) runs.push({ x, width: 1, level });
  });
  return runs;
}

/** 100% 丢包加斜纹,不靠颜色深浅也能和其他等级分开。 */
function hatch(ctx: CanvasRenderingContext2D, x: number, y: number, width: number, height: number, color: string) {
  const gap = 6 * devicePixelRatio;
  ctx.save();
  ctx.beginPath();
  ctx.rect(x, y, width, height);
  ctx.clip();
  ctx.beginPath();
  // 起点对齐到画布的固定网格,相邻色块的斜纹才能接上
  for (let d = Math.floor((x - y - height) / gap) * gap; d < x + width - y; d += gap) {
    ctx.moveTo(d + y, y);
    ctx.lineTo(d + y + height, y + height);
  }
  ctx.strokeStyle = color;
  ctx.lineWidth = 1.5 * devicePixelRatio;
  ctx.stroke();
  ctx.restore();
}

const isPeak = ({ stroke }: Pick<ChartSeries, 'stroke'>) => stroke === 'dashed';

/** 描边比曲线每侧宽 2px。相差 4px 时,uPlot 的像素对齐偏移在 1、1.5、2、3 倍屏上都与曲线相同,两侧等宽。 */
const OUTLINE = 4;

/**
 * 实际交给 uPlot 的线,从下层到上层。
 * 长时间范围里曲线很密,峰值线画在下层才不会盖住平均值。
 * ping 图的曲线会穿过丢包色块,先用同样的数据画一条底色描边,曲线两侧始终是卡片底色(ui-spec §6.3)。
 */
export function drawnLines({ series, lossRate }: ChartModel): (ChartSeries & { outline?: boolean })[] {
  const lines = [...series].sort((a, b) => Number(isPeak(b)) - Number(isPeak(a)));
  return lossRate ? [...lines.map((s) => ({ ...s, outline: true })), ...lines] : lines;
}

/** 两侧都是空值的孤立点连不成线,单独画点,否则会看不见。 */
export function isolatedPoints(values: ArrayLike<number | null | undefined>) {
  const indexes: number[] = [];
  for (let i = 0; i < values.length; i += 1) {
    if (values[i] != null && values[i - 1] == null && values[i + 1] == null) indexes.push(i);
  }
  return indexes;
}

const DASHES = { solid: undefined, dashed: [4, 4], dotted: [1.5, 3] };

/** getModel 让数据刷新、范围切换时不必重建实例。 */
export function plotOptions(
  getModel: () => ChartModel,
  size: { width: number; height: number },
  onCursor: (index: number | null) => void,
  /** 图表所在元素,颜色从这里读:每张图的 --chart-* 由自己的指标决定 */
  scope: Element,
): uPlot.Options {
  const css = getComputedStyle(scope);
  const token = (name: string) => css.getPropertyValue(name).trim();
  const font = `${token('--text-xs')} ${token('--font-sans')}`;
  const { yKind, series } = getModel();
  const y = Y_AXES[yKind];
  const grid = { stroke: token('--chart-grid'), width: 1 };
  // 只有一条实线时才填充,多条会互相遮盖;ping 图的背景留给丢包色块
  const filled = series.filter((s) => !isPeak(s)).length === 1 && !getModel().lossRate;
  const axis = { stroke: token('--color-text-muted'), font, grid, ticks: { show: false } };

  return {
    ...size,
    padding: [8, 20, 0, 0],
    legend: { show: false },
    cursor: { y: false, drag: { x: false, y: false } },
    scales: {
      x: { time: true, range: () => [getModel().window.from, getModel().window.to] },
      y: {
        range: (_u, _min, max) => (yKind === 'percent' ? [0, 100] : [0, Math.max(y.minMax, (max ?? 0) * 1.1)]),
      },
    },
    axes: [
      {
        ...axis,
        size: X_AXIS_HEIGHT,
        space: 56,
        incrs: () => X_AXES[getModel().window.range].incrs,
        values: (_u, splits) => splits.map((ts) => X_AXES[getModel().window.range].format(new Date(ts * 1000))),
      },
      {
        ...axis,
        size: y.size,
        space: 36,
        ...(y.incrs && { incrs: y.incrs }),
        values: (_u, splits) => splits.map(y.tick),
      },
    ],
    series: [
      {},
      ...drawnLines(getModel()).map(({ label, color, stroke, outline }) => {
        const paint = token(outline ? '--color-surface' : `--chart-${color}`);
        const extra = outline ? OUTLINE : 0;
        return {
          label,
          stroke: paint,
          width: (isPeak({ stroke }) ? 1 : 1.5) + extra,
          fill: filled && !isPeak({ stroke }) ? token('--chart-fill') : undefined,
          dash: DASHES[stroke],
          points: {
            show: () => false,
            filter: (u: uPlot, index: number) => isolatedPoints(u.data[index]),
            size: 4 + extra,
            fill: paint,
          },
        };
      }),
    ],
    hooks: {
      setCursor: [(u) => onCursor(u.cursor.idx ?? null)],
      drawClear: [
        (u) => {
          const { lossRate, timestamps, window } = getModel();
          if (!lossRate) return;
          const { left, top, width, height } = u.bbox;
          const toX = (ts: number) => u.valToPos(ts, 'x', true) - left;
          u.ctx.save();
          for (const run of lossRuns(timestamps, lossRate, window.step, width, toX)) {
            u.ctx.fillStyle = token(`--loss-${run.level}`);
            u.ctx.fillRect(left + run.x, top, run.width, height);
            if (run.level === 5) hatch(u.ctx, left + run.x, top, run.width, height, token('--loss-hatch'));
          }
          u.ctx.restore();
        },
      ],
    },
  };
}
