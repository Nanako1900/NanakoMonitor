import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import uPlot from 'uplot';
import 'uplot/dist/uPlot.min.css';
import { formatDateTime } from '../lib/format';
import { useColorKey, useNearViewport } from '../lib/hooks';
import { drawOrder, plotOptions } from './plot';
import type { ChartModel } from './series';

const toData = (model: ChartModel) => [model.timestamps, ...drawOrder(model.series).map((s) => s.values)] as uPlot.AlignedData;

/** 序列个数和颜色在创建实例时就定下,序列增减、切换主题或对比度时必须用新的 key 重建。 */
function Plot({ model, onCursor }: { model: ChartModel; onCursor: (index: number | null) => void }) {
  const container = useRef<HTMLDivElement>(null);
  const plot = useRef<uPlot | null>(null);
  const latest = useRef(model);

  useLayoutEffect(() => {
    latest.current = model;
    plot.current?.setData(toData(model));
  }, [model]);

  useEffect(() => {
    const element = container.current!;
    const size = () => ({ width: element.clientWidth, height: element.clientHeight });
    const u = new uPlot(plotOptions(() => latest.current, size(), onCursor, element), toData(latest.current), element);
    plot.current = u;

    const observer = new ResizeObserver(() => u.setSize(size()));
    observer.observe(element);

    // uPlot 只处理鼠标;触屏上横向拖动移动光标,纵向仍可滚动页面(touch-action: pan-y)
    const moveCursor = (event: PointerEvent) => {
      if (event.pointerType === 'mouse') return;
      const box = u.over.getBoundingClientRect();
      const left = Math.min(box.width, Math.max(0, event.clientX - box.left));
      u.setCursor({ left, top: event.clientY - box.top });
    };
    u.over.addEventListener('pointerdown', moveCursor);
    u.over.addEventListener('pointermove', moveCursor);

    return () => {
      observer.disconnect();
      plot.current = null;
      u.destroy();
    };
  }, [onCursor]);

  return <div ref={container} className="chart-canvas" />;
}

function Legend({ model, cursor }: { model: ChartModel; cursor: number | null }) {
  // 没有光标时显示最新一个点
  const last = model.timestamps.length - 1;
  const index = cursor == null || cursor > last ? last : cursor;
  return (
    <div className="chart-legend">
      <p className="chart-legend-time">{formatDateTime(new Date(model.timestamps[index] * 1000))}</p>
      <dl>
        {model.series.map((s) => (
          <div key={s.label}>
            <dt>
              <span
                className={`chart-key chart-key--${s.stroke}`}
                style={{ color: `var(--chart-${s.color})` }}
              />
              {s.label}
            </dt>
            <dd>{s.text(index)}</dd>
          </div>
        ))}
        {model.extras?.map((extra) => (
          <div key={extra.label}>
            <dt>{extra.label}</dt>
            <dd>{extra.text(index)}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

interface ChartProps {
  model: ChartModel;
  /** 标题右侧的内容 */
  heading?: ReactNode;
  /** 正在换成另一个时间范围的数据 */
  refreshing: boolean;
}

export function Chart({ model, heading, refreshing }: ChartProps) {
  const root = useRef<HTMLElement>(null);
  const near = useNearViewport(root);
  const colors = useColorKey();
  const [cursor, setCursor] = useState<number | null>(null);
  const empty = model.timestamps.length === 0;

  return (
    <article ref={root} className="card chart" data-metric={model.metric} aria-busy={refreshing}>
      <header className="chart-heading">
        <h3>{model.title}</h3>
        {heading}
      </header>
      <div className="chart-plot" role="img" aria-label={model.label}>
        {empty && <p className="chart-empty">该时间范围内暂无数据</p>}
        {!empty && !near && <div className="skeleton chart-canvas" />}
        {!empty && near && <Plot key={`${model.series.length}-${colors}`} model={model} onCursor={setCursor} />}
        {refreshing && (
          <div className="chart-mask">
            <span className="spinner" />
          </div>
        )}
      </div>
      {!empty && <Legend model={model} cursor={cursor} />}
    </article>
  );
}

export function ChartSkeleton() {
  return (
    <div className="card chart">
      <div className="skeleton skeleton-line" />
      <div className="skeleton chart-plot" />
      <div className="skeleton skeleton-legend" />
    </div>
  );
}
