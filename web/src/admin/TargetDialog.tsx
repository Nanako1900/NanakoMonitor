import { useCallback, useEffect, useState, type ReactNode } from 'react';
import { adminApi } from '../api/admin';
import type { ApiError } from '../api/client';
import type { AdminPingTarget, CreatePingTargetRequest, UpdatePingTargetRequest } from '../api/types';
import { Dialog, FormError } from '../components/Dialog';
import { StatusBadge } from '../components/StatusBadge';
import { TextField } from '../components/TextField';
import { useAction } from '../lib/hooks';
import { useRequest } from '../lib/useRequest';
import { isValidAddress, isValidPort, nameError } from '../lib/validate';
import { adminLive } from '../live/adminLive';
import { useLive } from '../live/liveStore';
import { FormButtons, serverFieldError } from './forms';

type Field = 'name' | 'address' | 'port' | 'machine_ids';
const FIELDS: Field[] = ['name', 'address', 'port', 'machine_ids'];

interface TargetForm extends Omit<CreatePingTargetRequest, 'port'> {
  port: string;
}

const NEW_TARGET: TargetForm = {
  name: '',
  type: 'icmp',
  address: '',
  port: '',
  scope: 'all',
  machine_ids: [],
  enabled: true,
};

const toForm = ({ name, type, address, port, scope, machine_ids, enabled }: AdminPingTarget): TargetForm => ({
  name,
  type,
  address,
  port: port == null ? '' : String(port),
  scope,
  machine_ids,
  enabled,
});

const toRequest = ({ name, type, address, port, scope, machine_ids, enabled }: TargetForm): CreatePingTargetRequest => ({
  name: name.trim(),
  type,
  address: address.trim(),
  port: type === 'tcp' ? Number(port) : null,
  scope,
  machine_ids: scope === 'selected' ? machine_ids : [],
  enabled,
});

function validate(form: TargetForm): Partial<Record<Field, string>> {
  return {
    name: nameError(form.name, '请填写目标名称'),
    address: isValidAddress(form.address.trim()) ? undefined : '地址格式不合法,需为有效 IPv4、IPv6 或域名',
    port: form.type === 'icmp' || isValidPort(form.port) ? undefined : 'TCP 目标端口必须在 1 到 65535 之间',
    machine_ids: form.scope === 'all' || form.machine_ids.length > 0 ? undefined : '请至少选择一台机器',
  };
}

/** 只留下有变化的字段;机器的勾选先后不算变化。 */
function changedFields(next: CreatePingTargetRequest, target: AdminPingTarget): UpdatePingTargetRequest {
  const comparable = (value: unknown) => (Array.isArray(value) ? [...value].sort().join() : value);
  return Object.fromEntries(
    Object.entries(next).filter(([key, value]) => comparable(value) !== comparable(target[key as keyof typeof next])),
  );
}

interface TargetDialogProps {
  /** 不传为新建 */
  target?: AdminPingTarget;
  onSaved: (target: AdminPingTarget) => void;
  onGone: (id: string) => void;
  onClose: () => void;
}

export function TargetDialog({ target, onSaved, onGone, onClose }: TargetDialogProps) {
  const [form, setForm] = useState<TargetForm>(target ? toForm(target) : NEW_TARGET);
  const [checked, setChecked] = useState<Partial<Record<Field, boolean>>>({});
  const { busy, error, run } = useAction();

  const errors = validate(form);
  const request = toRequest(form);
  const changes = target && changedFields(request, target);
  const update = (patch: Partial<TargetForm>) => setForm((current) => ({ ...current, ...patch }));
  const check = (field: Field) => setChecked((current) => ({ ...current, [field]: true }));
  const errorOf = (field: Field) => (checked[field] && errors[field]) || serverFieldError(error, field);
  const onField = FIELDS.some((field) => serverFieldError(error, field));

  function submit() {
    FIELDS.forEach(check);
    if (FIELDS.some((field) => errors[field])) return;
    void run(async () => {
      try {
        onSaved(await (target ? adminApi.updateTarget(target.id, changes!) : adminApi.createTarget(request)));
      } catch (cause) {
        if (!target || (cause as ApiError).code !== 'TARGET_NOT_FOUND') throw cause;
        onGone(target.id);
      }
    });
  }

  return (
    <Dialog
      title={target ? '编辑目标' : '新建目标'}
      busy={busy}
      onClose={onClose}
      onSubmit={submit}
      footer={
        <FormButtons
          submit="保存"
          submitting="保存中…"
          busy={busy}
          unchanged={changes && Object.keys(changes).length === 0}
          onCancel={onClose}
        />
      }
    >
      <TextField
        label="名称"
        value={form.name}
        onChange={(name) => update({ name })}
        onBlur={() => check('name')}
        error={errorOf('name')}
        counted
        initialFocus
      />
      <Choices legend="类型">
        <Radio name="type" label="ICMP" checked={form.type === 'icmp'} onSelect={() => update({ type: 'icmp' })} />
        <Radio name="type" label="TCP" checked={form.type === 'tcp'} onSelect={() => update({ type: 'tcp' })} />
      </Choices>
      <TextField
        label="地址"
        value={form.address}
        onChange={(address) => update({ address })}
        onBlur={() => check('address')}
        error={errorOf('address')}
        placeholder="IPv4、IPv6 或域名"
        autoCapitalize="none"
        spellCheck={false}
      />
      {form.type === 'tcp' && (
        <TextField
          label="端口"
          type="number"
          min={1}
          max={65535}
          value={form.port}
          onChange={(port) => update({ port })}
          onBlur={() => check('port')}
          error={errorOf('port')}
        />
      )}
      <Choices legend="应用范围">
        <Radio
          name="scope"
          label="全部机器(包括以后新增的机器)"
          checked={form.scope === 'all'}
          onSelect={() => update({ scope: 'all' })}
        />
        <Radio
          name="scope"
          label="指定机器"
          checked={form.scope === 'selected'}
          onSelect={() => update({ scope: 'selected' })}
        />
      </Choices>
      {form.scope === 'selected' && (
        <MachinePicker
          selected={form.machine_ids}
          onChange={(machine_ids) => {
            update({ machine_ids });
            check('machine_ids');
          }}
          error={errorOf('machine_ids')}
        />
      )}
      <label className="check">
        <input
          type="checkbox"
          checked={form.enabled}
          onChange={(event) => update({ enabled: event.target.checked })}
        />
        <span>启用</span>
      </label>
      <FormError message={onField ? undefined : error?.message} />
    </Dialog>
  );
}

function Choices({ legend, children }: { legend: string; children: ReactNode }) {
  return (
    <fieldset className="choices">
      <legend>{legend}</legend>
      <div className="choices-row">{children}</div>
    </fieldset>
  );
}

interface RadioProps {
  name: string;
  label: string;
  checked: boolean;
  onSelect: () => void;
}

function Radio({ name, label, checked, onSelect }: RadioProps) {
  return (
    <label className="check">
      <input type="radio" name={name} checked={checked} onChange={onSelect} />
      <span>{label}</span>
    </label>
  );
}

interface MachinePickerProps {
  selected: string[];
  onChange: (ids: string[]) => void;
  error?: string;
}

/** 候选机器包括不公开的;实时连接已经有机器表时直接用,不等列表接口。 */
function MachinePicker({ selected, onChange, error }: MachinePickerProps) {
  const load = useCallback((signal: AbortSignal) => adminApi.listMachines(signal), []);
  const { data, error: loadError, retry } = useRequest(load);
  useEffect(() => {
    if (data) adminLive.seed(data.machines);
  }, [data]);
  const machines = useLive(adminLive, (s) => s.machines);

  if (!machines) {
    return loadError ? (
      <div className="picker picker--message" role="alert">
        <p>机器列表加载失败</p>
        <button type="button" className="button button--plain" onClick={retry}>
          重试
        </button>
      </div>
    ) : (
      <div className="picker skeleton skeleton-block" aria-busy="true" aria-label="加载中" />
    );
  }

  // 已删除的机器不再提交,否则服务端会拒绝整个请求
  const ids = machines.map((m) => m.id);
  const toggle = (id: string, checked: boolean) =>
    onChange(ids.filter((other) => (other === id ? checked : selected.includes(other))));

  return (
    <fieldset className="choices">
      <legend>机器</legend>
      <div className="picker-tools">
        <button type="button" className="button button--plain" onClick={() => onChange(ids)}>
          全选
        </button>
        <button type="button" className="button button--plain" onClick={() => onChange([])}>
          清空
        </button>
      </div>
      <div className="picker">
        {machines.length === 0 && <p className="muted">还没有机器</p>}
        {machines.map((machine) => (
          <label key={machine.id} className="check">
            <input
              type="checkbox"
              checked={selected.includes(machine.id)}
              onChange={(event) => toggle(machine.id, event.target.checked)}
            />
            <span className="picker-name">{machine.name}</span>
            <StatusBadge machine={machine} showSeen={false} />
          </label>
        ))}
      </div>
      <FormError message={error} />
    </fieldset>
  );
}
