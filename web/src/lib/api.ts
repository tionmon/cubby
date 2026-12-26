export class ApiError extends Error {
  status: number;
  code?: string;
  constructor(status: number, message: string, code?: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

export async function api<T = unknown>(url: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  const method = (init.method || 'GET').toUpperCase();
  if (method !== 'GET' && method !== 'HEAD') {
    headers.set('X-Cubby', '1');
  }
  if (init.body && typeof init.body === 'string' && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const res = await fetch(url, {
    ...init,
    headers,
    credentials: 'same-origin',
  });
  if (!res.ok) {
    let msg = res.statusText || `HTTP ${res.status}`;
    let code: string | undefined;
    const raw = await res.text().catch(() => '');
    if (raw) {
      try {
        const data = JSON.parse(raw);
        if (data?.error) msg = data.error;
        else if (data?.message) msg = data.message;
        if (data?.code) code = data.code;
      } catch {
        msg = raw.slice(0, 200);
      }
    }
    throw new ApiError(res.status, msg, code);
  }
  if (res.status === 204) return undefined as T;
  const ct = res.headers.get('Content-Type') || '';
  if (ct.includes('application/json')) {
    return (await res.json()) as T;
  }
  return (await res.text()) as unknown as T;
}

export const apiPost = <T = unknown>(url: string, body?: unknown) =>
  api<T>(url, { method: 'POST', body: body !== undefined ? JSON.stringify(body) : undefined });

export const apiPatch = <T = unknown>(url: string, body?: unknown) =>
  api<T>(url, { method: 'PATCH', body: body !== undefined ? JSON.stringify(body) : undefined });

export const apiPut = <T = unknown>(url: string, body?: unknown) =>
  api<T>(url, { method: 'PUT', body: body !== undefined ? JSON.stringify(body) : undefined });

export const apiDelete = <T = unknown>(url: string, body?: unknown) =>
  api<T>(url, { method: 'DELETE', body: body !== undefined ? JSON.stringify(body) : undefined });
