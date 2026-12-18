import { useState } from 'react';
import { adminApi } from '../api/admin';
import type { AdminMachine, MachineKeyIssuedResponse } from '../api/types';
import { Dialog, FormError } from '../components/Dialog';
import { TextField } from '../components/TextField';
import { useAction } from '../lib/hooks';
import { nameError } from '../lib/validate';
import { FormButtons, serverFieldError } from './forms';

const EMPTY_NAME = '请填写机器名称';

interface CreateMachineDialogProps {
  onCreated: (issued: MachineKeyIssuedResponse) => void;
  onClose: () => void;
}

export function CreateMachineDialog({ onCreated, onClose }: CreateMachineDialogProps) {
  const [name, setName] = useState('');
  const [isPublic, setIsPublic] = useState(true);
  const [checked, setChecked] = useState(false);
  const { busy, error, run } = useAction();
  const fieldError = serverFieldError(error, 'name');

  function submit() {
    setChecked(true);
    if (nameError(name, EMPTY_NAME)) return;
    void run(async () => onCreated(await adminApi.createMachine({ name: name.trim(), is_public: isPublic })));
  }

  return (
    <Dialog
      title="添加机器"
      busy={busy}
      onClose={onClose}
      onSubmit={submit}
      footer={<FormButtons submit="创建" submitting="创建中…" busy={busy} onCancel={onClose} />}
    >
      <TextField
        label="名称"
        value={name}
        onChange={setName}
        onBlur={() => setChecked(true)}
        error={(checked && nameError(name, EMPTY_NAME)) || fieldError}
        counted
        initialFocus
      />
      <label className="check">
        <input type="checkbox" checked={isPublic} onChange={(event) => setIsPublic(event.target.checked)} />
        <span>
          公开显示
          <span className="muted small">在公开页面显示这台机器</span>
        </span>
      </label>
      <FormError message={fieldError ? undefined : error?.message} />
    </Dialog>
  );
}

interface RenameMachineDialogProps {
  machine: AdminMachine;
  onSaved: (machine: AdminMachine) => void;
  onClose: () => void;
}

export function RenameMachineDialog({ machine, onSaved, onClose }: RenameMachineDialogProps) {
  const [name, setName] = useState(machine.name);
  const { busy, error, run } = useAction();
  const fieldError = serverFieldError(error, 'name');

  function submit() {
    if (nameError(name, EMPTY_NAME)) return;
    void run(async () => onSaved(await adminApi.updateMachine(machine.id, { name: name.trim() })));
  }

  return (
    <Dialog
      title="改名"
      busy={busy}
      onClose={onClose}
      onSubmit={submit}
      footer={
        <FormButtons
          submit="保存"
          submitting="保存中…"
          busy={busy}
          unchanged={name.trim() === machine.name}
          onCancel={onClose}
        />
      }
    >
      <TextField
        label="名称"
        value={name}
        onChange={setName}
        error={nameError(name, EMPTY_NAME) || fieldError}
        counted
        initialFocus="select"
      />
      <FormError message={fieldError ? undefined : error?.message} />
    </Dialog>
  );
}
