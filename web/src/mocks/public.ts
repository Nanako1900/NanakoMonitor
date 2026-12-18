import { isRange } from '../charts/series';
import type { HistoryRange, PublicMachineSummary } from '../api/types';
import { metricsHistory, pingHistory } from './history';
import { mockError, route, type MockResult } from './http';
import { createMachines, createTargets, nextMetrics } from './machines';
import { currentScenario } from './scenario';
import { registerChannel } from './socket';

const REALTIME_MS = 2000;
const BASE = '/api/v1/public';

export function registerPublicMocks() {
  const scenario = currentScenario();
  let machines = createMachines(scenario);

  const replace = (machine: PublicMachineSummary) => {
    machines = machines.map((m) => (m.id === machine.id ? machine : m));
  };
  const withMachine = (id: string, respond: (machine: PublicMachineSummary) => MockResult) => {
    const machine = machines.find((m) => m.id === id);
    return machine ? respond(machine) : mockError(404, 'MACHINE_NOT_FOUND', '机器不存在');
  };
  const withRange = (range: string | null, respond: (range: HistoryRange) => MockResult) =>
    isRange(range) ? respond(range) : mockError(400, 'INVALID_RANGE', 'range 必须为 1h、6h、24h、7d、30d 或 1y 之一');

  route('GET', `${BASE}/machines`, () => ({ body: { server_time: new Date().toISOString(), machines } }));
  route('GET', `${BASE}/machines/:machine_id`, ({ params }) =>
    withMachine(params.machine_id, (machine) => ({
      body: {
        server_time: new Date().toISOString(),
        machine,
        ping_targets: createTargets(machine.id, scenario),
      },
    })),
  );
  route('GET', `${BASE}/machines/:machine_id/metrics`, ({ params, query }) =>
    withMachine(params.machine_id, (machine) =>
      withRange(query.get('range'), (range) => ({ body: metricsHistory(machine, range) })),
    ),
  );
  route('GET', `${BASE}/machines/:machine_id/ping`, ({ params, query }) =>
    withMachine(params.machine_id, (machine) =>
      withRange(query.get('range'), (range) => ({
        body: pingHistory(machine, createTargets(machine.id, scenario), range),
      })),
    ),
  );

  registerChannel(`${BASE}/ws`, (socket) => {
    socket.push('snapshot', { machines });

    const timers = [
      setInterval(() => {
        for (const machine of machines) {
          if (!machine.online || !machine.latest_metrics) continue;
          const next = {
            ...machine,
            last_seen_at: new Date().toISOString(),
            latest_metrics: nextMetrics(machine.latest_metrics),
          };
          replace(next);
          const { id, online, last_seen_at, latest_metrics } = next;
          socket.push('realtime', { machine_id: id, online, last_seen_at, latest_metrics });
        }
      }, REALTIME_MS),
    ];
    const later = (ms: number, run: () => void) => timers.push(setTimeout(run, ms));
    const upsert = (machine: PublicMachineSummary) => {
      replace(machine);
      socket.push('machine_upserted', { machine });
    };

    const first = machines[0];
    if (scenario === 'flap') {
      later(5000, () => upsert({ ...first, online: false, latest_metrics: null }));
      later(15_000, () => upsert({ ...first, last_seen_at: new Date().toISOString() }));
    }
    if (scenario === 'removed') {
      later(5000, () => {
        machines = machines.slice(1);
        socket.push('machine_removed', { machine_id: first.id });
      });
    }
    return () => timers.forEach(clearInterval);
  });
}
