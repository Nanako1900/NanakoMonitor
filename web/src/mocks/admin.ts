import type {
  AdminMachine,
  AdminMachineListResponse,
  AdminPingTarget,
  AdminSessionResponse,
  CreateMachineRequest,
  CreatePingTargetRequest,
  UpdateMachineRequest,
  UpdatePingTargetRequest,
} from '../api/types';
import { isValidAddress, isValidPort, nameError } from '../lib/validate';
import type { MockBackend } from './backend';
import { historyHandlers, machineNotFound, now } from './historyRoutes';
import { mockError, route, type Handler, type MockResult } from './http';
import { newMachine, PANEL_VERSION, SCRIPTS_URL } from './machines';
import type { Scenario } from './scenario';
import { registerChannel } from './socket';

const BASE = '/api/v1/admin';
const SESSION_EXPIRED = 4401;
const EXPIRE_AFTER_MS = 5000;

const AVATAR = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" fill="#9333ea"/><circle cx="16" cy="12" r="6" fill="#fff"/><path d="M4 32a12 12 0 0 1 24 0" fill="#fff"/></svg>',
)}`;

const unauthorized = () => mockError(401, 'UNAUTHORIZED', '未登录或会话已失效');
const targetNotFound = () => mockError(404, 'TARGET_NOT_FOUND', 'Ping 目标不存在');
const invalid = (field: string, message: string) => mockError(400, 'VALIDATION_ERROR', message, { field });
const invalidName = () => invalid('name', '名称长度必须在 1 到 50 个字符之间');

export function registerAdminMocks(backend: MockBackend, scenario: Scenario) {
  let signedIn = scenario !== 'unauthorized';

  /** 鉴权顺序与契约一致:会话 → 白名单 → 来源。 */
  function reject(method: string): MockResult | undefined {
    if (!signedIn) return unauthorized();
    if (scenario === 'forbidden') return mockError(403, 'FORBIDDEN', '当前账号已不在管理员白名单中');
    if (method === 'GET') return undefined;
    if (scenario === 'origin') return mockError(403, 'ORIGIN_MISMATCH', '请求 Origin 与 PUBLIC_URL 不一致');
    if (scenario === 'write-error') return mockError(500, 'INTERNAL_ERROR', '写入数据失败');
  }
  const adminRoute = (method: string, path: string, handler: Handler) =>
    route(method, BASE + path, (context) => reject(method) ?? handler(context));

  const session = (): AdminSessionResponse => ({
    sub: '0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f',
    name: 'nanako',
    picture: scenario === 'no-avatar' ? '' : AVATAR,
    expires_at: new Date(Date.now() + 7 * 86400_000).toISOString(),
    panel_version: PANEL_VERSION,
  });
  adminRoute('GET', '/session', () => ({ body: session() }));
  adminRoute('POST', '/session/logout', () => {
    signedIn = false;
    backend.closeAdminSockets(SESSION_EXPIRED);
    return { status: 204 };
  });

  registerChannel(
    `${BASE}/ws`,
    (socket) => {
      const disconnect = backend.connect('admin', socket);
      if (scenario === 'expired') {
        setTimeout(() => {
          signedIn = false;
          backend.closeAdminSockets(SESSION_EXPIRED);
        }, EXPIRE_AFTER_MS);
      }
      return disconnect;
    },
    () => signedIn && scenario !== 'forbidden' && scenario !== 'origin',
  );

  // ---------- 机器 ----------

  const machineList = (): AdminMachineListResponse => ({
    server_time: now(),
    panel_version: PANEL_VERSION,
    uninstall_command: `curl -fsSL ${SCRIPTS_URL}/uninstall.sh | sh`,
    machines: backend.machines(),
  });
  const withMachine =
    (respond: (machine: AdminMachine, body: unknown) => MockResult): Handler =>
    ({ params, body }) => {
      const machine = backend.find(params.machine_id);
      return machine ? respond(machine, body) : machineNotFound();
    };
  function issueKey(machine: AdminMachine) {
    const agent_key = `nm_${randomKey()}`;
    backend.upsert(machine);
    backend.agentConnectsLater(machine.id);
    return {
      machine,
      agent_key,
      install_command: `curl -fsSL ${SCRIPTS_URL}/install.sh | sh -s -- --server ${window.location.origin} --key ${agent_key} --version ${PANEL_VERSION}`,
    };
  }

  const history = historyHandlers(backend, backend.find);
  adminRoute('GET', '/machines', () => ({ body: machineList() }));
  adminRoute('POST', '/machines', ({ body }) => {
    const { name, is_public = true } = body as CreateMachineRequest;
    if (nameError(name, 'empty')) return invalidName();
    const sort_order = Math.max(0, ...backend.machines().map((m) => m.sort_order)) + 1;
    return { status: 201, body: issueKey(newMachine(crypto.randomUUID(), name.trim(), is_public, sort_order)) };
  });
  adminRoute('PUT', '/machine-order', ({ body }) => {
    const { machine_ids } = body as { machine_ids: string[] };
    const ids = backend.machines().map((m) => m.id);
    if (machine_ids.length !== ids.length || !ids.every((id) => machine_ids.includes(id))) {
      return mockError(400, 'VALIDATION_ERROR', 'machine_ids 必须不重复地包含当前全部机器 ID');
    }
    for (const machine of backend.machines()) {
      const sort_order = machine_ids.indexOf(machine.id) + 1;
      if (sort_order !== machine.sort_order) backend.upsert({ ...machine, sort_order, updated_at: now() });
    }
    return { body: machineList() };
  });
  adminRoute('GET', '/machines/:machine_id', withMachine((machine) => ({
    body: { server_time: now(), machine, ping_targets: backend.targetsFor(machine.id) },
  })));
  adminRoute('PATCH', '/machines/:machine_id', withMachine((machine, body) => {
    const patch = body as UpdateMachineRequest;
    if (patch.name !== undefined && nameError(patch.name, 'empty')) return invalidName();
    const next = { ...machine, ...patch, name: (patch.name ?? machine.name).trim(), updated_at: now() };
    backend.upsert(next);
    return { body: next };
  }));
  adminRoute('DELETE', '/machines/:machine_id', withMachine((machine) => {
    backend.remove(machine.id);
    return { status: 204 };
  }));
  adminRoute('POST', '/machines/:machine_id/regenerate-key', withMachine((machine) => ({
    body: issueKey({ ...machine, online: false, latest_metrics: null, updated_at: now() }),
  })));
  adminRoute('GET', '/machines/:machine_id/metrics', history.metrics);
  adminRoute('GET', '/machines/:machine_id/ping', history.ping);

  // ---------- ping 目标 ----------

  const { targets } = backend;
  const indexOf = (id: string) => targets.findIndex((t) => t.id === id);
  function invalidTarget(target: AdminPingTarget) {
    if (nameError(target.name, 'empty')) return invalidName();
    if (!isValidAddress(target.address)) return invalid('address', '地址格式不合法,需为有效 IPv4、IPv6 或域名');
    if (target.type === 'tcp' ? !isValidPort(String(target.port)) : target.port != null) {
      return invalid('port', 'TCP 目标端口必须在 1 到 65535 之间');
    }
    if (target.scope === 'all') return undefined;
    if (target.machine_ids.length === 0) return invalid('machine_ids', '指定机器范围至少需要选择一台机器');
    if (!target.machine_ids.every(backend.find)) return invalid('machine_ids', '包含不存在的机器');
  }

  adminRoute('GET', '/ping-targets', () => ({ body: { targets } }));
  adminRoute('POST', '/ping-targets', ({ body }) => {
    const target: AdminPingTarget = {
      ...(body as CreatePingTargetRequest),
      id: crypto.randomUUID(),
      sort_order: Math.max(0, ...targets.map((t) => t.sort_order)) + 1,
      created_at: now(),
      updated_at: now(),
    };
    const problem = invalidTarget(target);
    if (problem) return problem;
    targets.push(target);
    return { status: 201, body: target };
  });
  adminRoute('PATCH', '/ping-targets/:target_id', ({ params, body }) => {
    const index = indexOf(params.target_id);
    if (index < 0) return targetNotFound();
    const patch = body as UpdatePingTargetRequest;
    const next = { ...targets[index], ...patch, updated_at: now() };
    if (next.scope === 'all') next.machine_ids = [];
    // 机器被删光的目标仍可以停用,只有改动范围时才要求至少一台
    const problem = patch.scope || patch.machine_ids || next.machine_ids.length ? invalidTarget(next) : undefined;
    if (problem) return problem;
    targets[index] = next;
    return { body: next };
  });
  adminRoute('DELETE', '/ping-targets/:target_id', ({ params }) => {
    const index = indexOf(params.target_id);
    if (index < 0) return targetNotFound();
    targets.splice(index, 1);
    return { status: 204 };
  });
}

/** 每次随机生成,仓库里不出现像密钥的字符串。 */
function randomKey() {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=/g, '');
}
