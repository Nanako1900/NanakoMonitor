import { useId, type InputHTMLAttributes } from 'react';
import { NAME_MAX, nameLength } from '../lib/validate';

interface TextFieldProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'onChange' | 'value'> {
  label: string;
  value: string;
  onChange: (value: string) => void;
  error?: string;
  /** 右下角显示字数"{n}/50" */
  counted?: boolean;
  /** 打开对话框时聚焦;select 表示同时全选 */
  initialFocus?: boolean | 'select';
}

export function TextField({ label, value, onChange, error, counted, initialFocus, ...input }: TextFieldProps) {
  const id = useId();
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input
        {...input}
        id={id}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        aria-invalid={!!error}
        aria-describedby={`${id}-error`}
        data-autofocus={initialFocus || undefined}
      />
      {/* 这一行始终占位:失焦时才出现错误文字,不能把下面的按钮顶开 */}
      <div className="field-note">
        <span id={`${id}-error`} className="form-error" role="alert">
          {error}
        </span>
        {counted && (
          <span className="muted">
            {nameLength(value)}/{NAME_MAX}
          </span>
        )}
      </div>
    </div>
  );
}
