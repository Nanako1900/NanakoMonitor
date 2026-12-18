import { useEffect, useRef, useState } from 'react';
import { copyText } from '../lib/clipboard';
import { Icon } from './Icon';

interface CopyBlockProps {
  /** 复制按钮的可读名称,如"复制安装命令" */
  label: string;
  text: string;
  onCopied?: () => void;
}

export function CopyBlock({ label, text, onCopied }: CopyBlockProps) {
  const block = useRef<HTMLPreElement>(null);
  const [result, setResult] = useState<'copied' | 'failed'>();

  useEffect(() => {
    if (result !== 'copied') return;
    const timer = window.setTimeout(() => setResult(undefined), 2000);
    return () => window.clearTimeout(timer);
  }, [result]);

  const selectAll = () => window.getSelection()?.selectAllChildren(block.current!);

  async function copy() {
    if (await copyText(text)) {
      setResult('copied');
      onCopied?.();
    } else {
      setResult('failed');
      selectAll();
    }
  }

  return (
    <div className="copy-block">
      <button type="button" className="button button--plain" aria-label={label} onClick={() => void copy()}>
        <Icon name={result === 'copied' ? 'check' : 'copy'} />
        {result === 'copied' ? '已复制' : '复制'}
      </button>
      {/* 内容可能含 key:不交给浏览器的网页翻译 */}
      <pre ref={block} translate="no" onClick={selectAll}>
        {text}
      </pre>
      <div className="small" aria-live="polite">
        {result === 'copied' && <span className="visually-hidden">已复制到剪贴板</span>}
        {result === 'failed' && '无法自动复制,请手动复制已选中的内容'}
      </div>
    </div>
  );
}
