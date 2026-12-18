import { useState } from 'react';
import type { ApiError } from '../api/client';
import { toast } from '../lib/toast';

interface SwitchProps {
  label: string;
  checked: boolean;
  /** 保存新值;成功后由调用方更新 checked,失败时保持原值并提示。 */
  onChange: (checked: boolean) => Promise<void>;
}

/** 保存期间用 aria-disabled 而不是 disabled,键盘焦点不会丢。 */
export function Switch({ label, checked, onChange }: SwitchProps) {
  const [saving, setSaving] = useState(false);

  async function toggle() {
    if (saving) return;
    setSaving(true);
    try {
      await onChange(!checked);
    } catch (error) {
      toast(`修改失败:${(error as ApiError).message}`);
    } finally {
      setSaving(false);
    }
  }

  return (
    <button
      type="button"
      role="switch"
      className="switch"
      aria-label={label}
      aria-checked={checked}
      aria-disabled={saving}
      aria-busy={saving}
      onClick={() => void toggle()}
    >
      <span className="switch-track" />
    </button>
  );
}
