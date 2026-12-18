import { request } from './client';
import type {
  HistoryRange,
  MetricsHistoryResponse,
  PingHistoryResponse,
  PublicMachineDetailResponse,
  PublicMachineListResponse,
} from './types';

const BASE = '/api/v1/public';
const machinePath = (id: string) => `${BASE}/machines/${encodeURIComponent(id)}`;

export const PUBLIC_WS_PATH = `${BASE}/ws`;

export const publicApi = {
  listMachines: (signal?: AbortSignal) => request<PublicMachineListResponse>(`${BASE}/machines`, { signal }),
  getMachine: (id: string, signal?: AbortSignal) => request<PublicMachineDetailResponse>(machinePath(id), { signal }),
  getMetrics: (id: string, range: HistoryRange, signal?: AbortSignal) =>
    request<MetricsHistoryResponse>(`${machinePath(id)}/metrics?range=${range}`, { signal }),
  getPing: (id: string, range: HistoryRange, signal?: AbortSignal) =>
    request<PingHistoryResponse>(`${machinePath(id)}/ping?range=${range}`, { signal }),
};
