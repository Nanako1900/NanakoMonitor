import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import { adminApi } from '../api/admin';
import type { ApiError } from '../api/client';
import type { AdminMachine, MachineKeyIssuedResponse } from '../api/types';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { CopyBlock } from '../components/CopyBlock';
import { Dialog } from '../components/Dialog';
import { ErrorState } from '../components/ErrorState';
import { Icon } from '../components/Icon';
import { copyText } from '../lib/clipboard';
import { useTitle } from '../lib/hooks';
import { toast } from '../lib/toast';
import { useRequest } from '../lib/useRequest';
import { adminLive } from '../live/adminLive';
import { upsertMachine, useLive } from '../live/liveStore';
import { InstallDialog } from './InstallDialog';
import { ListSkeleton } from './ListSkeleton';
import { CreateMachineDialog, RenameMachineDialog } from './MachineForms';
import { MachineList, type MachineActions } from './MachineList';

type OpenDialog =
  | { kind: 'create' }
  | { kind: 'rename' | 'regenerate' | 'delete' | 'upgrade'; machine: AdminMachine }
  // 明文 key 只存在于这个状态里,关闭对话框即丢弃(AC-12)
  | { kind: 'install'; issued: MachineKeyIssuedResponse; renewed: boolean };

const upsert = (machine: AdminMachine) => adminLive.update((list) => upsertMachine(list, machine));
const isGone = (error: unknown) => (error as ApiError).code === 'MACHINE_NOT_FOUND';

export function Machines() {
  useTitle('机器管理');
  const load = useCallback((signal: AbortSignal) => adminApi.listMachines(signal), []);
  const { data, error, retry } = useRequest(load);
  useEffect(() => {
    if (data) adminLive.seed(data.machines);
  }, [data]);
  const machines = useLive(adminLive, (s) => s.machines);

  const [dialog, setDialog] = useState<OpenDialog | null>(null);
  const [announcement, setAnnouncement] = useState('');
  const [moving, setMoving] = useState(false);
  const title = useRef<HTMLHeadingElement>(null);
  const close = useCallback(() => setDialog(null), []);

  const move = useCallback(async (id: string, offset: -1 | 1) => {
    const before = adminLive.getState().machines ?? [];
    const ids = before.map((m) => m.id);
    const from = ids.indexOf(id);
    const to = from + offset;
    if (from < 0 || to < 0 || to >= ids.length) return;
    [ids[from], ids[to]] = [ids[to], ids[from]];

    setMoving(true);
    const rollback = new Map(before.map((m, index) => [m.id, { index, sort_order: m.sort_order }]));
    // 与服务端一样重排为 1..N,期间到达的推送才不会把顺序打乱
    adminLive.update((list) =>
      list
        .map((m) => (ids.includes(m.id) ? { ...m, sort_order: ids.indexOf(m.id) + 1 } : m))
        .sort((a, b) => a.sort_order - b.sort_order),
    );
    try {
      const response = await adminApi.reorderMachines(ids);
      adminLive.update(() => response.machines);
      setAnnouncement(`${before[from].name} 已移到第 ${to + 1} 位`);
    } catch (cause) {
      const indexOf = (m: AdminMachine) => rollback.get(m.id)?.index ?? Infinity;
      adminLive.update((list) =>
        list
          .map((m) => ({ ...m, sort_order: rollback.get(m.id)?.sort_order ?? m.sort_order }))
          .sort((a, b) => indexOf(a) - indexOf(b)),
      );
      toast(`调整顺序失败:${(cause as ApiError).message}`);
    } finally {
      setMoving(false);
    }
  }, []);

  const actions = useMemo<MachineActions>(
    () => ({
      move: (id, offset) => void move(id, offset),
      open: (kind, machine) => setDialog({ kind, machine }),
      setPublic: async (id, is_public) => upsert(await adminApi.updateMachine(id, { is_public })),
      copyUpgrade: async (machine) => {
        if (await copyText(machine.upgrade_command)) toast('已复制到剪贴板');
        else setDialog({ kind: 'upgrade', machine });
      },
    }),
    [move],
  );

  function showIssued(issued: MachineKeyIssuedResponse, renewed: boolean) {
    upsert(issued.machine);
    setDialog({ kind: 'install', issued, renewed });
  }

  /** 关闭确认框并移除该行;行已不在,焦点放到列表标题。 */
  function dropRow(id: string, message: string) {
    flushSync(() => {
      setDialog(null);
      adminLive.update((list) => list.filter((m) => m.id !== id));
    });
    title.current?.focus();
    toast(message);
  }

  async function regenerate({ id }: AdminMachine) {
    try {
      showIssued(await adminApi.regenerateKey(id), true);
    } catch (cause) {
      if (!isGone(cause)) throw cause;
      dropRow(id, '这台机器已不存在');
    }
  }

  async function remove({ id, name }: AdminMachine) {
    try {
      await adminApi.deleteMachine(id);
      dropRow(id, `已删除「${name}」`);
    } catch (cause) {
      if (!isGone(cause)) throw cause;
      dropRow(id, '这台机器已不存在');
    }
  }

  const addButton = (
    <button type="button" className="button" onClick={() => setDialog({ kind: 'create' })}>
      添加机器
    </button>
  );

  return (
    <>
      <div className="page-title">
        <h1 ref={title} tabIndex={-1}>
          机器{machines && `(${machines.length})`}
        </h1>
        {machines && addButton}
      </div>

      {!machines && error && <ErrorState message={error.message} onRetry={retry} />}
      {!machines && !error && <ListSkeleton />}
      {machines?.length === 0 && (
        <div className="state card">
          <Icon name="server" className="state-icon" />
          <h2>还没有机器</h2>
          <p>添加一台机器,复制安装命令到服务器上用 root 执行,几分钟内就能在这里看到它。</p>
          {addButton}
        </div>
      )}
      {!!machines?.length && <MachineList machines={machines} moving={moving} actions={actions} />}

      {data && (
        <details className="card disclosure">
          <summary>
            <Icon name="chevron" />
            卸载命令
          </summary>
          <p>在被监控的机器上用 root 执行。卸载后这台机器在面板上显示为离线,不会自动删除。</p>
          <CopyBlock label="复制卸载命令" text={data.uninstall_command} />
        </details>
      )}
      <div className="visually-hidden" aria-live="polite">
        {announcement}
      </div>

      {dialog?.kind === 'create' && (
        <CreateMachineDialog onCreated={(issued) => showIssued(issued, false)} onClose={close} />
      )}
      {dialog?.kind === 'rename' && (
        <RenameMachineDialog
          machine={dialog.machine}
          onSaved={(machine) => {
            upsert(machine);
            close();
          }}
          onClose={close}
        />
      )}
      {dialog?.kind === 'regenerate' && (
        <ConfirmDialog
          title={`重新生成「${dialog.machine.name}」的 key?`}
          body="旧 key 会立即失效,正在运行的 agent 会断开。需要在这台机器上用新的安装命令重新执行一次。历史数据会保留。"
          confirmLabel="重新生成"
          busyLabel="重新生成中…"
          onConfirm={() => regenerate(dialog.machine)}
          onCancel={close}
        />
      )}
      {dialog?.kind === 'delete' && (
        <ConfirmDialog
          title={`删除机器「${dialog.machine.name}」?`}
          body="这台机器的全部历史数据会一起删除,它的 agent 将无法再连接。此操作无法撤销。"
          confirmLabel="删除"
          busyLabel="删除中…"
          onConfirm={() => remove(dialog.machine)}
          onCancel={close}
        />
      )}
      {dialog?.kind === 'install' && (
        <InstallDialog issued={dialog.issued} renewed={dialog.renewed} onClose={close} />
      )}
      {dialog?.kind === 'upgrade' && (
        <Dialog
          title={`「${dialog.machine.name}」的升级命令`}
          onClose={close}
          footer={
            <button type="button" className="button" onClick={close}>
              完成
            </button>
          }
        >
          <p>无法自动复制,请手动复制下面的命令。</p>
          <CopyBlock label="复制升级命令" text={dialog.machine.upgrade_command} />
        </Dialog>
      )}
    </>
  );
}
