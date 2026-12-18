import type { AdminPingTarget } from '../api/types';

/** TCP 目标带端口,IPv6 加方括号:`[2001:db8::1]:443`。 */
export function formatAddress({ type, address, port }: Pick<AdminPingTarget, 'type' | 'address' | 'port'>) {
  if (type !== 'tcp') return address;
  return address.includes(':') ? `[${address}]:${port}` : `${address}:${port}`;
}
