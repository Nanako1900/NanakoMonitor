import { describe, expect, it } from 'vitest';
import {
  formatBytes,
  formatDateTime,
  formatRate,
  formatRelative,
  formatStep,
  formatUptime,
  formatUsedOfTotal,
  percentOf,
} from './format';

describe('format', () => {
  it('字节量用 1024 进制、1 位小数,进位时换单位', () => {
    expect(formatBytes(0)).toBe('0.0 B');
    expect(formatBytes(2147483648)).toBe('2.0 GiB');
    expect(formatBytes(1024 ** 2 - 1)).toBe('1.0 MiB');
    expect(formatBytes(5000 * 1024 ** 4)).toBe('5000.0 TiB');
    expect(formatBytes(null)).toBe('—');
    expect(formatRate(1250000)).toBe('1.2 MiB/s');
    expect(formatUsedOfTotal(2 * 1024 ** 3, 4 * 1024 ** 3)).toBe('2.0 / 4.0 GiB');
  });

  it('总量为 0 时没有百分比', () => {
    expect(percentOf(0, 0)).toBeNull();
    expect(percentOf(1, 4)).toBe(25);
  });

  it('运行时长按天、小时、分分档', () => {
    expect(formatUptime(864210)).toBe('10 天 0 小时');
    expect(formatUptime(3600 * 5 + 120)).toBe('5 小时 2 分');
    expect(formatUptime(119)).toBe('1 分');
  });

  it('相对时间的边界', () => {
    const now = Date.parse('2026-12-17T12:00:00Z');
    const ago = (seconds: number) => formatRelative(new Date(now - seconds * 1000), now);
    expect([ago(-5), ago(59), ago(60), ago(3599), ago(3600), ago(86399), ago(86400)]).toEqual([
      '刚刚',
      '刚刚',
      '1 分钟前',
      '59 分钟前',
      '1 小时前',
      '23 小时前',
      '1 天前',
    ]);
  });

  it('绝对时间与精度', () => {
    expect(formatDateTime(new Date(2026, 11, 7, 8, 4, 2))).toBe('2026-12-07 08:04:02');
    expect([30, 60, 300, 3600].map(formatStep)).toEqual(['30 秒', '1 分钟', '5 分钟', '1 小时']);
  });
});
