import { accessState, forbidAccess, redirectToLogin } from './adminAccess';
import { ApiError, request, type RequestOptions } from './client';
import type {
  AdminMachine,
  AdminMachineDetailResponse,
  AdminMachineListResponse,
  AdminPingTarget,
  AdminPingTargetListResponse,
  AdminSessionResponse,
  CreateMachineRequest,
  CreatePingTargetRequest,
  HistoryRange,
  MachineKeyIssuedResponse,
  MetricsHistoryResponse,
  PingHistoryResponse,
  UpdateMachineRequest,
  UpdatePingTargetRequest,
} from './types';

const BASE = '/api/v1/admin';
const machinePath = (id: string) => `${BASE}/machines/${encodeURIComponent(id)}`;
const targetPath = (id: string) => `${BASE}/ping-targets/${encodeURIComponent(id)}`;

export const ADMIN_WS_PATH = `${BASE}/ws`;
export const ORIGIN_MISMATCH_HINT = '请求来源与面板地址不一致,请通过面板配置的地址(PUBLIC_URL)访问后台';

/** 管理接口统一处理会话失效、无权限和来源不一致(ui-spec §3.6),页面只需要显示 error.message。 */
async function adminRequest<T>(path: string, options?: RequestOptions): Promise<T> {
  try {
    return await request<T>(path, options);
  } catch (error) {
    if (error instanceof ApiError) {
      if (error.code === 'UNAUTHORIZED' && !accessState().leaving) return redirectToLogin();
      if (error.code === 'FORBIDDEN') forbidAccess();
      if (error.code === 'ORIGIN_MISMATCH') throw new ApiError(error.code, ORIGIN_MISMATCH_HINT, error.status);
    }
    throw error;
  }
}

export const adminApi = {
  getSession: (signal?: AbortSignal) => adminRequest<AdminSessionResponse>(`${BASE}/session`, { signal }),
  logout: () => adminRequest<void>(`${BASE}/session/logout`, { method: 'POST' }),

  listMachines: (signal?: AbortSignal) => adminRequest<AdminMachineListResponse>(`${BASE}/machines`, { signal }),
  getMachine: (id: string, signal?: AbortSignal) =>
    adminRequest<AdminMachineDetailResponse>(machinePath(id), { signal }),
  getMetrics: (id: string, range: HistoryRange, signal?: AbortSignal) =>
    adminRequest<MetricsHistoryResponse>(`${machinePath(id)}/metrics?range=${range}`, { signal }),
  getPing: (id: string, range: HistoryRange, signal?: AbortSignal) =>
    adminRequest<PingHistoryResponse>(`${machinePath(id)}/ping?range=${range}`, { signal }),
  createMachine: (body: CreateMachineRequest) =>
    adminRequest<MachineKeyIssuedResponse>(`${BASE}/machines`, { method: 'POST', body }),
  updateMachine: (id: string, body: UpdateMachineRequest) =>
    adminRequest<AdminMachine>(machinePath(id), { method: 'PATCH', body }),
  reorderMachines: (machine_ids: string[]) =>
    adminRequest<AdminMachineListResponse>(`${BASE}/machine-order`, { method: 'PUT', body: { machine_ids } }),
  regenerateKey: (id: string) =>
    adminRequest<MachineKeyIssuedResponse>(`${machinePath(id)}/regenerate-key`, { method: 'POST' }),
  deleteMachine: (id: string) => adminRequest<void>(machinePath(id), { method: 'DELETE' }),

  listTargets: (signal?: AbortSignal) => adminRequest<AdminPingTargetListResponse>(`${BASE}/ping-targets`, { signal }),
  createTarget: (body: CreatePingTargetRequest) =>
    adminRequest<AdminPingTarget>(`${BASE}/ping-targets`, { method: 'POST', body }),
  updateTarget: (id: string, body: UpdatePingTargetRequest) =>
    adminRequest<AdminPingTarget>(targetPath(id), { method: 'PATCH', body }),
  deleteTarget: (id: string) => adminRequest<void>(targetPath(id), { method: 'DELETE' }),
};
