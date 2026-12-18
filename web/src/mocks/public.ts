import type { PublicPingTarget } from '../api/types';
import { toPublic, type MockBackend } from './backend';
import { historyHandlers, machineNotFound, now } from './historyRoutes';
import { route } from './http';
import { registerChannel } from './socket';

const BASE = '/api/v1/public';

export function registerPublicMocks(backend: MockBackend) {
  const find = (id: string) => {
    const machine = backend.find(id);
    return machine?.is_public ? machine : undefined;
  };
  const history = historyHandlers(backend, find);

  route('GET', `${BASE}/machines`, () => ({ body: { server_time: now(), machines: backend.publicMachines() } }));
  route('GET', `${BASE}/machines/:machine_id`, ({ params }) => {
    const machine = find(params.machine_id);
    if (!machine) return machineNotFound();
    const ping_targets = backend
      .targetsFor(machine.id)
      .map(({ id, name, type, sort_order }): PublicPingTarget => ({ id, name, type, sort_order }));
    return { body: { server_time: now(), machine: toPublic(machine), ping_targets } };
  });
  route('GET', `${BASE}/machines/:machine_id/metrics`, history.metrics);
  route('GET', `${BASE}/machines/:machine_id/ping`, history.ping);
  registerChannel(`${BASE}/ws`, (socket) => backend.connect('public', socket));
}
