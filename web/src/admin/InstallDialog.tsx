import { useEffect, useState } from 'react';
import { flushSync } from 'react-dom';
import type { MachineKeyIssuedResponse } from '../api/types';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { CopyBlock } from '../components/CopyBlock';
import { Dialog } from '../components/Dialog';
import { Icon } from '../components/Icon';
import { adminLive } from '../live/adminLive';

interface InstallDialogProps {
  issued: MachineKeyIssuedResponse;
  /** 重新生成 key 后打开,而不是新建机器 */
  renewed: boolean;
  onClose: () => void;
}

/** 安装命令和 key 只显示这一次(AC-12):只经 props 传入,不写入存储、地址栏或日志。 */
export function InstallDialog({ issued, renewed, onClose }: InstallDialogProps) {
  const { machine, agent_key, install_command } = issued;
  const [copied, setCopied] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [connected, setConnected] = useState(false);

  // 只认打开之后推来的上线事件,不看响应或机器表里可能属于旧 agent 的状态
  useEffect(
    () =>
      adminLive.onUpserted((pushed) => {
        if (pushed.id === machine.id && pushed.online) setConnected(true);
      }),
    [machine.id],
  );

  const requestClose = () => (copied ? onClose() : setConfirming(true));
  const onCopied = () => setCopied(true);

  return (
    <>
      <Dialog
        title={renewed ? `「${machine.name}」的新安装命令` : `安装「${machine.name}」`}
        onClose={requestClose}
        footer={
          <button type="button" className="button" onClick={requestClose}>
            完成
          </button>
        }
      >
        <div className="banner">
          <Icon name="alert" className="icon--warning" />
          <p>
            <strong>安装命令包含这台机器的 key,只显示这一次。</strong> 关闭后无法再次查看,只能重新生成。
          </p>
        </div>
        <h3>安装命令</h3>
        <CopyBlock label="复制安装命令" text={install_command} onCopied={onCopied} />
        <p className="muted small">
          在服务器上用 root 执行。支持 Debian、Ubuntu 等使用 systemd 的 Linux(amd64 / arm64)。
        </p>
        <details className="disclosure">
          <summary>
            <Icon name="chevron" />
            仅 key
          </summary>
          <CopyBlock label="复制 key" text={agent_key} onCopied={onCopied} />
        </details>
        <p className="connection" aria-live="polite">
          {connected ? (
            <>
              <Icon name="online" className="icon--online" />
              已连接,机器在线
            </>
          ) : (
            <>
              <span className="spinner spinner--small" aria-hidden="true" />
              等待 agent 连接…
            </>
          )}
        </p>
      </Dialog>
      {confirming && (
        <ConfirmDialog
          title="确定关闭?"
          body="关闭后无法再次查看安装命令和 key。"
          cancelLabel="返回复制"
          confirmLabel="仍然关闭"
          onCancel={() => setConfirming(false)}
          onConfirm={() => {
            // 先关掉内层,外层关闭时焦点才能回到打开它的按钮
            flushSync(() => setConfirming(false));
            onClose();
          }}
        />
      )}
    </>
  );
}
