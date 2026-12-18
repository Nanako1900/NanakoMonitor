import type { AdminMachine, HistoryRange } from '../api/types';
import { isRange } from '../charts/series';
import type { MockBackend } from './backend';
import { metricsHistory, pingHistory } from './history';
import { mockError, type Handler, type MockResult } from './http';

export const now = () => new Date().toISOString();
export const machineNotFound = () => mockError(404, 'MACHINE_NOT_FOUND', '机器不存在');

/** 公开端和管理端的历史接口只差能看到哪些机器。 */
export function historyHandlers(backend: MockBackend, find: (id: string) => AdminMachine | undefined) {
  const handler =
    (respond: (machine: AdminMachine, range: HistoryRange) => unknown): Handler =>
    ({ params, query }): MockResult => {
      const machine = find(params.machine_id);
      const range = query.get('range');
      if (!machine) return machineNotFound();
      if (!isRange(range)) return mockError(400, 'INVALID_RANGE', 'range 必须为 1h、6h、24h、7d、30d 或 1y 之一');
      return { body: respond(machine, range) };
    };
  return {
    metrics: handler(metricsHistory),
    ping: handler((machine, range) => pingHistory(machine, backend.targetsFor(machine.id), range)),
  };
}
