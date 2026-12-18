import { expect, it } from 'vitest';
import { formatAddress } from './target';
import { isValidAddress, isValidPort, nameError } from './validate';

it('名称去掉首尾空白后按 Unicode 字符计 1–50 个(AC-10)', () => {
  expect(nameError('  ', '请填写')).toBe('请填写');
  expect(nameError(`  ${'😀'.repeat(50)}  `, '请填写')).toBeUndefined();
  expect(nameError('名'.repeat(51), '请填写')).toBe('名称不能超过 50 个字符');
});

it('地址只接受 IPv4、IPv6 或 RFC 1123 域名(AC-31)', () => {
  const label = 'a'.repeat(63);
  for (const ok of ['1.2.3.4', '2001:db8::1', '::ffff:1.2.3.4', 'example.com', 'localhost', '4a.example', label]) {
    expect(isValidAddress(ok), ok).toBe(true);
  }
  const bad = [
    '',
    '256.1.1.1',
    '1.2.3',
    '1.2.3.4.',
    '01.2.3.4',
    '1.2.3.4:80',
    '[2001:db8::1]',
    '2001:db8::1%eth0',
    '2001:::1',
    'http://example.com',
    'example.com/path',
    'a b.com',
    '-a.com',
    'a-.com',
    'a..com',
    `a${label}`,
    Array(5).fill(label).join('.'),
  ];
  for (const value of bad) expect(isValidAddress(value), value).toBe(false);
});

it('端口为 1–65535 的整数', () => {
  expect(['1', '65535'].every(isValidPort)).toBe(true);
  expect(['', '0', '65536', '-1', '1.5', '1e3'].some(isValidPort)).toBe(false);
});

it('TCP 目标的地址带端口,IPv6 加方括号', () => {
  expect(formatAddress({ type: 'icmp', address: '2001:db8::1', port: null })).toBe('2001:db8::1');
  expect(formatAddress({ type: 'tcp', address: '2001:db8::1', port: 443 })).toBe('[2001:db8::1]:443');
  expect(formatAddress({ type: 'tcp', address: 'example.com', port: 80 })).toBe('example.com:80');
});
