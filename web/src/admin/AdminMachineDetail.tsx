import { adminApi } from '../api/admin';
import type { AdminMachine } from '../api/types';
import { EMPTY } from '../lib/format';
import { formatAddress } from '../lib/target';
import { adminLive } from '../live/adminLive';
import { DetailContent } from '../pages/MachineDetail';

export function AdminMachineDetail({ id }: { id: string }) {
  return (
    <DetailContent
      id={id}
      api={adminApi}
      store={adminLive}
      back={{ href: '/admin', label: '← 机器管理' }}
      missing={{ message: '机器不存在', link: '返回机器管理' }}
      meta={renderMeta}
      targetAddress={formatAddress}
    />
  );
}

const renderMeta = ({ ipv4, ipv6, agent_version, is_public }: AdminMachine) => (
  <p className="detail-meta">
    IPv4 <code>{ipv4 ?? EMPTY}</code> · IPv6 <code>{ipv6 ?? EMPTY}</code> · agent <code>{agent_version ?? EMPTY}</code>{' '}
    · {is_public ? '公开' : '不公开'}
  </p>
);
