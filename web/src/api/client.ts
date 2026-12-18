import type { ErrorResponse } from './types';

/** 网络失败或响应不是约定的 JSON 时使用的前端错误码,其余 code 均来自契约。 */
export const NETWORK_ERROR = 'NETWORK_ERROR';

export class ApiError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly status = 0,
    readonly details: Record<string, unknown> | null = null,
  ) {
    super(message);
    this.name = 'ApiError';
  }
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  body?: unknown;
  signal?: AbortSignal;
}

/** 公开接口和管理接口共用。失败时抛 ApiError;主动取消时原样抛出 AbortError。 */
export async function request<T>(path: string, { method = 'GET', body, signal }: RequestOptions = {}): Promise<T> {
  let response: Response;
  let payload: unknown;
  try {
    response = await fetch(path, {
      method,
      signal,
      headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    payload = response.status === 204 ? undefined : await response.json();
  } catch (cause) {
    if (signal?.aborted) throw cause;
    throw networkError();
  }
  if (!response.ok) {
    const error = (payload as Partial<ErrorResponse> | null)?.error;
    if (!error?.code) throw networkError(response.status);
    throw new ApiError(error.code, error.message, response.status, error.details ?? null);
  }
  return payload as T;
}

function networkError(status?: number) {
  return new ApiError(NETWORK_ERROR, '网络连接失败,请检查网络后重试', status);
}
