import { useState } from 'react';

/** 没有头像或加载失败时显示名字首字(AC-2)。名字由旁边的文字或按钮给出,这里不重复播报。 */
export function Avatar({ name, picture }: { name: string; picture: string }) {
  const [failed, setFailed] = useState(false);
  if (!picture || failed) {
    return (
      <span className="avatar" aria-hidden="true">
        {[...name][0]}
      </span>
    );
  }
  return <img className="avatar" src={picture} alt="" referrerPolicy="no-referrer" onError={() => setFailed(true)} />;
}
