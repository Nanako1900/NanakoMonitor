import { useCallback, useEffect, useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import { adminApi } from '../api/admin';
import type { ApiError } from '../api/client';
import type { AdminPingTarget } from '../api/types';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { ErrorState } from '../components/ErrorState';
import { Icon } from '../components/Icon';
import { Switch } from '../components/Switch';
import { useIsWide, useTitle } from '../lib/hooks';
import { formatAddress } from '../lib/target';
import { toast } from '../lib/toast';
import { useRequest } from '../lib/useRequest';
import { ListSkeleton } from './ListSkeleton';
import { TargetDialog } from './TargetDialog';

type OpenDialog = { kind: 'create' } | { kind: 'edit' | 'delete'; target: AdminPingTarget };

const GONE = '这个目标已不存在';
const isGone = (error: unknown) => (error as ApiError).code === 'TARGET_NOT_FOUND';

export function Targets() {
  useTitle('Ping 目标');
  const load = useCallback((signal: AbortSignal) => adminApi.listTargets(signal), []);
  const { data, error, retry } = useRequest(load);
  const [targets, setTargets] = useState<AdminPingTarget[] | null>(null);
  useEffect(() => {
    if (data) setTargets(data.targets);
  }, [data]);

  const [dialog, setDialog] = useState<OpenDialog | null>(null);
  const title = useRef<HTMLHeadingElement>(null);
  const close = () => setDialog(null);

  function upsert(target: AdminPingTarget) {
    setTargets((list) =>
      [...(list ?? []).filter((t) => t.id !== target.id), target].sort(
        (a, b) => a.sort_order - b.sort_order || a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id),
      ),
    );
  }

  /** 关闭对话框并移除该行;行已不在,焦点放到列表标题。 */
  function dropRow(id: string, message: string) {
    flushSync(() => {
      setDialog(null);
      setTargets((list) => list && list.filter((t) => t.id !== id));
    });
    title.current?.focus();
    toast(message);
  }

  async function remove({ id, name }: AdminPingTarget) {
    try {
      await adminApi.deleteTarget(id);
      dropRow(id, `已删除「${name}」`);
    } catch (cause) {
      if (!isGone(cause)) throw cause;
      dropRow(id, GONE);
    }
  }

  const addButton = (
    <button type="button" className="button" onClick={() => setDialog({ kind: 'create' })}>
      新建目标
    </button>
  );

  return (
    <>
      <div className="page-title">
        <h1 ref={title} tabIndex={-1}>
          Ping 目标{targets && `(${targets.length})`}
        </h1>
        {targets && addButton}
      </div>
      <p className="muted page-hint">保存后,应用范围内的在线机器会在 2 分钟内按新设置开始或停止测试。</p>

      {!targets && error && <ErrorState message={error.message} onRetry={retry} />}
      {!targets && !error && <ListSkeleton />}
      {targets?.length === 0 && (
        <div className="state card">
          <Icon name="target" className="state-icon" />
          <h2>还没有 ping 目标</h2>
          <p>新建一个目标,应用范围内的机器会每秒探测一次并每分钟汇总延迟和丢包。</p>
          {addButton}
        </div>
      )}
      {!!targets?.length && (
        <TargetList
          targets={targets}
          onToggle={async ({ id }, enabled) => upsert(await adminApi.updateTarget(id, { enabled }))}
          onOpen={(kind, target) => setDialog({ kind, target })}
        />
      )}

      {(dialog?.kind === 'create' || dialog?.kind === 'edit') && (
        <TargetDialog
          target={dialog.kind === 'edit' ? dialog.target : undefined}
          onSaved={(target) => {
            upsert(target);
            close();
            toast('已保存');
          }}
          onGone={(id) => dropRow(id, GONE)}
          onClose={close}
        />
      )}
      {dialog?.kind === 'delete' && (
        <ConfirmDialog
          title={`删除目标「${dialog.target.name}」?`}
          body="所有机器到这个目标的历史延迟和丢包数据会一起删除。此操作无法撤销。如果只是暂时不测,可以改为停用。"
          confirmLabel="删除"
          busyLabel="删除中…"
          onConfirm={() => remove(dialog.target)}
          onCancel={close}
        />
      )}
    </>
  );
}

interface TargetListProps {
  targets: AdminPingTarget[];
  onToggle: (target: AdminPingTarget, enabled: boolean) => Promise<void>;
  onOpen: (kind: 'edit' | 'delete', target: AdminPingTarget) => void;
}

function TargetList({ targets, onToggle, onOpen }: TargetListProps) {
  const wide = useIsWide();

  const toggle = (target: AdminPingTarget) => (
    <Switch label={`启用 ${target.name}`} checked={target.enabled} onChange={(enabled) => onToggle(target, enabled)} />
  );
  const buttons = (target: AdminPingTarget) => (
    <>
      <button
        type="button"
        className="button button--plain"
        aria-label={`编辑 ${target.name}`}
        onClick={() => onOpen('edit', target)}
      >
        编辑
      </button>
      <button
        type="button"
        className="button button--plain button--danger-text"
        aria-label={`删除 ${target.name}`}
        onClick={() => onOpen('delete', target)}
      >
        删除
      </button>
    </>
  );
  const name = (target: AdminPingTarget) => (
    <span className="admin-name" title={target.name}>
      {target.name}
    </span>
  );

  if (!wide) {
    return (
      <ul className="admin-cards">
        {targets.map((target) => (
          <li key={target.id} className={target.enabled ? 'card' : 'card muted'}>
            <div className="admin-card-title">
              {name(target)}
              <span className="tag">{target.type.toUpperCase()}</span>
            </div>
            <dl className="admin-card-list">
              <dt>地址</dt>
              <dd className="mono truncate" title={formatAddress(target)}>
                {formatAddress(target)}
              </dd>
              <dt>应用范围</dt>
              <dd>{scopeText(target)}</dd>
            </dl>
            <div className="row-actions">
              {toggle(target)}
              <span className="row-actions-label" aria-hidden="true">
                启用
              </span>
              {buttons(target)}
            </div>
          </li>
        ))}
      </ul>
    );
  }
  return (
    <table className="card admin-table target-table">
      <thead>
        <tr>
          {['名称', '类型', '地址', '应用范围', '启用', '操作'].map((heading) => (
            <th key={heading} scope="col">
              {heading}
            </th>
          ))}
        </tr>
      </thead>
      <tbody>
        {targets.map((target) => (
          <tr key={target.id} className={target.enabled ? undefined : 'muted'}>
            <td>{name(target)}</td>
            <td>{target.type.toUpperCase()}</td>
            <td className="mono truncate" title={formatAddress(target)}>
              {formatAddress(target)}
            </td>
            <td>{scopeText(target)}</td>
            <td>{toggle(target)}</td>
            <td>
              <div className="row-actions">{buttons(target)}</div>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const scopeText = ({ scope, machine_ids }: AdminPingTarget) =>
  scope === 'all' ? '全部机器' : `指定 ${machine_ids.length} 台`;
