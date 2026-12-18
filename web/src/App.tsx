import { useEffect, type ReactNode } from 'react';
import { useLocation } from './lib/router';
import { publicLive } from './live/publicLive';
import { MachineDetail } from './pages/MachineDetail';
import { NotFound } from './pages/NotFound';
import { Overview } from './pages/Overview';

export function App() {
  const { pathname } = useLocation();
  const page = publicPage(pathname);
  return page ? <PublicArea>{page}</PublicArea> : <NotFound />;
}

function publicPage(pathname: string) {
  if (pathname === '/') return <Overview />;
  const id = /^\/machines\/([^/]+)\/?$/.exec(pathname)?.[1];
  if (!id) return null;
  try {
    const machineId = decodeURIComponent(id);
    return <MachineDetail key={machineId} id={machineId} />;
  } catch {
    return null; // 地址里有不合法的 % 转义
  }
}

/** 公开页面之间切换时保持同一条实时连接。 */
function PublicArea({ children }: { children: ReactNode }) {
  useEffect(() => {
    publicLive.start();
    return () => publicLive.stop();
  }, []);
  return children;
}
