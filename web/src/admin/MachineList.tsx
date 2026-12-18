import { memo } from 'react';
import type { AdminMachine } from '../api/types';
import { Icon } from '../components/Icon';
import { Menu } from '../components/Menu';
import { RelativeTime } from '../components/RelativeTime';
import { StatusBadge } from '../components/StatusBadge';
import { Switch } from '../components/Switch';
import { EMPTY } from '../lib/format';
import { useIsWide } from '../lib/hooks';
import { Link, navigate } from '../lib/router';

export interface MachineActions {
  move: (id: string, offset: -1 | 1) => void;
  open: (kind: 'rename' | 'regenerate' | 'delete', machine: AdminMachine) => void;
  setPublic: (id: string, isPublic: boolean) => Promise<void>;
  copyUpgrade: (machine: AdminMachine) => Promise<void>;
}

interface MachineListProps {
  machines: AdminMachine[];
  /** 正在保存顺序,期间不能再移动 */
  moving: boolean;
  /** 需要引用稳定,实时数据到达时只重绘变化的那一行 */
  actions: MachineActions;
}

export function MachineList({ machines, moving, actions }: MachineListProps) {
  const wide = useIsWide();
  const Row = wide ? MachineRow : MachineCard;
  const rows = machines.map((machine, index) => (
    <Row
      key={machine.id}
      machine={machine}
      canMoveUp={!moving && index > 0}
      canMoveDown={!moving && index < machines.length - 1}
      actions={actions}
    />
  ));
  if (!wide) return <ul className="admin-cards">{rows}</ul>;
  return (
    <table className="card admin-table machine-table">
      <thead>
        <tr>
          {['顺序', '名称', '状态', '最后在线', 'agent 版本', 'IP', '公开', '操作'].map((heading) => (
            <th key={heading} scope="col">
              {heading}
            </th>
          ))}
        </tr>
      </thead>
      <tbody>{rows}</tbody>
    </table>
  );
}

interface RowProps {
  machine: AdminMachine;
  canMoveUp: boolean;
  canMoveDown: boolean;
  actions: MachineActions;
}

const MachineRow = memo(function MachineRow(props: RowProps) {
  const { machine, actions } = props;
  return (
    <tr>
      <td>
        <MoveButtons {...props} />
      </td>
      <td>
        <DetailLink machine={machine} />
      </td>
      <td>
        <StatusBadge machine={machine} showSeen={false} />
      </td>
      <td>
        <LastSeen machine={machine} />
      </td>
      <td className="mono truncate" title={machine.agent_version ?? undefined}>
        {machine.agent_version ?? EMPTY}
      </td>
      <td className="mono">
        <Ip label="IPv4" value={machine.ipv4} />
        <Ip label="IPv6" value={machine.ipv6} />
      </td>
      <td>
        <PublicSwitch machine={machine} actions={actions} />
      </td>
      <td>
        <div className="row-actions">
          <RenameButton machine={machine} actions={actions} />
          <MoreMenu machine={machine} actions={actions} />
        </div>
      </td>
    </tr>
  );
});

const MachineCard = memo(function MachineCard(props: RowProps) {
  const { machine, actions } = props;
  return (
    <li className="card">
      <div className="admin-card-title">
        <DetailLink machine={machine} />
        <StatusBadge machine={machine} showSeen={false} />
      </div>
      <dl className="admin-card-list">
        <dt>最后在线</dt>
        <dd>
          <LastSeen machine={machine} />
        </dd>
        <dt>agent 版本</dt>
        <dd className="mono">{machine.agent_version ?? EMPTY}</dd>
        <dt>IPv4</dt>
        <dd className="mono">{machine.ipv4 ?? EMPTY}</dd>
        <dt>IPv6</dt>
        <dd className="mono">{machine.ipv6 ?? EMPTY}</dd>
      </dl>
      <div className="row-actions">
        <PublicSwitch machine={machine} actions={actions} />
        <span className="row-actions-label" aria-hidden="true">
          公开
        </span>
        <MoveButtons {...props} />
        <RenameButton machine={machine} actions={actions} />
        <MoreMenu machine={machine} actions={actions} />
      </div>
    </li>
  );
});

const detailPath = (machine: AdminMachine) => `/admin/machines/${encodeURIComponent(machine.id)}`;

function DetailLink({ machine }: { machine: AdminMachine }) {
  return (
    <Link className="admin-name" href={detailPath(machine)} title={machine.name}>
      {machine.name}
    </Link>
  );
}

function LastSeen({ machine: { online, last_seen_at } }: { machine: AdminMachine }) {
  if (online) return '在线';
  return last_seen_at ? <RelativeTime iso={last_seen_at} /> : EMPTY;
}

function Ip({ label, value }: { label: string; value: string | null }) {
  return (
    <div className="truncate" title={value ?? undefined}>
      <span className="visually-hidden">{label} </span>
      {value ?? EMPTY}
    </div>
  );
}

/** 用 aria-disabled 而不是 disabled:移动后焦点要留在同一个按钮上(ui-spec §8.8)。 */
function MoveButtons({ machine: { id, name }, canMoveUp, canMoveDown, actions }: RowProps) {
  const button = (label: string, icon: 'up' | 'down', offset: -1 | 1, enabled: boolean) => (
    <button
      type="button"
      className="button button--plain button--icon"
      aria-label={`${label} ${name}`}
      title={label}
      aria-disabled={!enabled}
      onClick={() => enabled && actions.move(id, offset)}
    >
      <Icon name={icon} />
    </button>
  );
  return (
    <div className="move-buttons">
      {button('上移', 'up', -1, canMoveUp)}
      {button('下移', 'down', 1, canMoveDown)}
    </div>
  );
}

type ActionProps = Pick<RowProps, 'machine' | 'actions'>;

function PublicSwitch({ machine: { id, name, is_public }, actions }: ActionProps) {
  return (
    <Switch label={`公开显示 ${name}`} checked={is_public} onChange={(checked) => actions.setPublic(id, checked)} />
  );
}

function RenameButton({ machine, actions }: ActionProps) {
  return (
    <button
      type="button"
      className="button button--plain"
      aria-label={`改名 ${machine.name}`}
      onClick={() => actions.open('rename', machine)}
    >
      改名
    </button>
  );
}

function MoreMenu({ machine, actions }: ActionProps) {
  return (
    <Menu
      label={`更多操作 ${machine.name}`}
      trigger="更多"
      items={[
        { label: '查看详情', onSelect: () => navigate(detailPath(machine)) },
        { label: '复制升级命令', onSelect: () => void actions.copyUpgrade(machine) },
        { label: '重新生成 key', onSelect: () => actions.open('regenerate', machine) },
        { label: '删除', danger: true, onSelect: () => actions.open('delete', machine) },
      ]}
    />
  );
}
