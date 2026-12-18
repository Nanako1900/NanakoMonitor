import type { AdminMachine, PublicMachineSummary } from '../api/types';
import { connectedMachine, createMachines, createTargets, nextMetrics } from './machines';
import type { Scenario } from './scenario';
import type { MockWebSocket } from './socket';

const REALTIME_MS = 2000;
/** 新建机器或重新生成 key 之后,多久模拟 agent 连上。 */
const AGENT_CONNECT_MS = 8000;

/** 公开端只能看到这些字段(browser-ws-protocol.md §1)。 */
export function toPublic(machine: AdminMachine): PublicMachineSummary {
  const { id, name, sort_order, online, last_seen_at, system_info, latest_metrics } = machine;
  return { id, name, sort_order, online, last_seen_at, system_info, latest_metrics };
}

/** 公开端和管理端的模拟接口共用的数据,刷新页面后复原。 */
export function createBackend(scenario: Scenario) {
  let machines = createMachines(scenario);
  const targets = createTargets(scenario);
  const sockets = { public: new Set<MockWebSocket>(), admin: new Set<MockWebSocket>() };

  const push = (audience: keyof typeof sockets, type: string, data: unknown) =>
    sockets[audience].forEach((socket) => socket.push(type, data));
  const find = (id: string) => machines.find((m) => m.id === id);
  const publicMachines = () => machines.filter((m) => m.is_public).map(toPublic);
  const sort = () => machines.sort((a, b) => a.sort_order - b.sort_order);

  function upsert(machine: AdminMachine) {
    const wasPublic = find(machine.id)?.is_public;
    machines = [...machines.filter((m) => m.id !== machine.id), machine];
    sort();
    push('admin', 'machine_upserted', { machine });
    if (machine.is_public) push('public', 'machine_upserted', { machine: toPublic(machine) });
    else if (wasPublic) push('public', 'machine_removed', { machine_id: machine.id });
  }

  function remove(id: string) {
    const wasPublic = find(id)?.is_public;
    machines = machines.filter((m) => m.id !== id);
    for (const target of targets) target.machine_ids = target.machine_ids.filter((other) => other !== id);
    push('admin', 'machine_removed', { machine_id: id });
    if (wasPublic) push('public', 'machine_removed', { machine_id: id });
  }

  function tick() {
    machines = machines.map((machine) => {
      if (!machine.online || !machine.latest_metrics) return machine;
      const last_seen_at = new Date().toISOString();
      const latest_metrics = nextMetrics(machine.latest_metrics);
      const data = { machine_id: machine.id, online: true, last_seen_at, latest_metrics };
      push('admin', 'realtime', data);
      if (machine.is_public) push('public', 'realtime', data);
      return { ...machine, last_seen_at, latest_metrics };
    });
  }

  function connect(audience: keyof typeof sockets, socket: MockWebSocket) {
    sockets[audience].add(socket);
    socket.push('snapshot', { machines: audience === 'admin' ? machines : publicMachines() });

    const timers = [setInterval(tick, REALTIME_MS)];
    const later = (ms: number, run: () => void) => timers.push(setTimeout(run, ms));
    const first = machines[0];
    if (scenario === 'flap') {
      later(5000, () => upsert({ ...first, online: false, latest_metrics: null }));
      later(15_000, () => upsert({ ...first, last_seen_at: new Date().toISOString() }));
    }
    if (scenario === 'removed') later(5000, () => remove(first.id));
    return () => {
      sockets[audience].delete(socket);
      timers.forEach(clearInterval);
    };
  }

  return {
    targets,
    find,
    upsert,
    remove,
    connect,
    publicMachines,
    machines: () => machines,
    /** 对该机器生效的目标 */
    targetsFor: (id: string) =>
      targets.filter((t) => t.enabled && (t.scope === 'all' || t.machine_ids.includes(id))),
    closeAdminSockets: (code: number) => sockets.admin.forEach((socket) => socket.close(code)),
    agentConnectsLater(id: string) {
      setTimeout(() => {
        const machine = find(id);
        if (machine) upsert(connectedMachine(machine));
      }, AGENT_CONNECT_MS);
    },
  };
}

export type MockBackend = ReturnType<typeof createBackend>;
