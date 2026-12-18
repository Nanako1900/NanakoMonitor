import { afterEach, expect, it, vi } from 'vitest';
import { request } from './client';

afterEach(() => vi.unstubAllGlobals());

const respondWith = (response: Response) => vi.stubGlobal('fetch', async () => response);

it('契约错误转成 ApiError', async () => {
  respondWith(
    Response.json(
      { error: { code: 'VALIDATION_ERROR', message: '名称为空', details: { field: 'name' } } },
      { status: 400 },
    ),
  );
  await expect(request('/api/x')).rejects.toMatchObject({
    code: 'VALIDATION_ERROR',
    message: '名称为空',
    status: 400,
    details: { field: 'name' },
  });
});

it('响应不是 JSON 或网络失败时给出统一提示', async () => {
  respondWith(new Response('404 page not found', { status: 404 }));
  await expect(request('/api/x')).rejects.toMatchObject({ message: '网络连接失败,请检查网络后重试' });
  vi.stubGlobal('fetch', async () => Promise.reject(new TypeError('Failed to fetch')));
  await expect(request('/api/x')).rejects.toMatchObject({ code: 'NETWORK_ERROR' });
});

it('写请求发送 JSON,204 没有响应体', async () => {
  const fetchMock = vi.fn(async () => new Response(null, { status: 204 }));
  vi.stubGlobal('fetch', fetchMock);
  await expect(request('/api/x', { method: 'PATCH', body: { name: 'a' } })).resolves.toBeUndefined();
  expect(fetchMock).toHaveBeenCalledWith(
    '/api/x',
    expect.objectContaining({ method: 'PATCH', body: '{"name":"a"}', headers: { 'Content-Type': 'application/json' } }),
  );
});
