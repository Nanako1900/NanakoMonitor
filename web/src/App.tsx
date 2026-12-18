import { useEffect, type ReactNode } from 'react';
import { AdminArea } from './admin/AdminArea';
import { AdminMachineDetail } from './admin/AdminMachineDetail';
import { Machines } from './admin/Machines';
import { Targets } from './admin/Targets';
import { useLocation } from './lib/router';
import { publicLive } from './live/publicLive';
import { MachineDetail } from './pages/MachineDetail';
import { NotFound } from './pages/NotFound';
import { Overview } from './pages/Overview';

export function App() {
  const { pathname } = useLocation();
  const inAdmin = /^\/admin(\/|$)/.test(pathname);
  const page = inAdmin ? adminPage(pathname) : publicPage(pathname);
  if (!page) return <NotFound />;
  return inAdmin ? <AdminArea>{page}</AdminArea> : <PublicArea>{page}</PublicArea>;
}

function publicPage(pathname: string) {
  if (pathname === '/') return <Overview />;
  const id = machineIdIn(pathname, /^\/machines\/([^/]+)\/?$/);
  return id && <MachineDetail key={id} id={id} />;
}

function adminPage(pathname: string) {
  if (/^\/admin\/?$/.test(pathname)) return <Machines />;
  if (/^\/admin\/targets\/?$/.test(pathname)) return <Targets />;
  const id = machineIdIn(pathname, /^\/admin\/machines\/([^/]+)\/?$/);
  return id && <AdminMachineDetail key={id} id={id} />;
}

function machineIdIn(pathname: string, pattern: RegExp) {
  const id = pattern.exec(pathname)?.[1];
  if (!id) return null;
  try {
    return decodeURIComponent(id);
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
