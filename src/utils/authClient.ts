/**
 * Thin fetch client for the daemon's /api/auth endpoints. Errors carry the
 * daemon's message so the login screen can show the real reason (wrong
 * password, vault secret unavailable, ...) instead of a generic failure.
 */
import { parseAuthSession, type AuthSession } from './authModel.ts';

export class AuthRequestError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = 'AuthRequestError';
    this.status = status;
  }
}

async function readErrorMessage(res: Response): Promise<string> {
  const text = await res.text().catch(() => '');
  if (!text) return `Request failed (HTTP ${res.status})`;
  try {
    const parsed = JSON.parse(text) as { error?: unknown; message?: unknown };
    if (typeof parsed.error === 'string' && parsed.error) return parsed.error;
    if (typeof parsed.message === 'string' && parsed.message) return parsed.message;
  } catch {
    // Plain-text error body (settings endpoints answer with text).
  }
  return text.length > 300 ? text.slice(0, 300) : text;
}

async function request<T>(url: string, init: RequestInit = {}): Promise<T> {
  const res = await fetch(url, {
    credentials: 'same-origin',
    headers: init.body ? { 'Content-Type': 'application/json', ...(init.headers ?? {}) } : init.headers,
    ...init,
  });
  if (!res.ok) {
    throw new AuthRequestError(await readErrorMessage(res), res.status);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

/** fetchAuthSession reads the current session (never throws for anonymity). */
export async function fetchAuthSession(): Promise<AuthSession> {
  const res = await fetch('/api/auth/session', { credentials: 'same-origin' });
  if (!res.ok) {
    throw new AuthRequestError(await readErrorMessage(res), res.status);
  }
  return parseAuthSession(await res.json());
}

/** loginLocal authenticates a local username/password account. */
export async function loginLocal(username: string, password: string): Promise<AuthSession> {
  return parseAuthSession(
    await request<unknown>('/api/auth/local/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    })
  );
}

/** bootstrapLocalAdmin creates the first admin account (loopback only). */
export async function bootstrapLocalAdmin(
  username: string,
  password: string,
  displayName?: string
): Promise<AuthSession> {
  return parseAuthSession(
    await request<unknown>('/api/auth/local/bootstrap', {
      method: 'POST',
      body: JSON.stringify({ username, password, displayName }),
    })
  );
}

/** logout revokes the server-side session and clears the cookie. */
export async function logout(): Promise<void> {
  await request<{ success: boolean }>('/api/auth/logout', { method: 'POST', body: JSON.stringify({}) });
}

/** oidcLoginURL is the browser entry point of the SSO flow. */
export function oidcLoginURL(returnTo?: string): string {
  const base = '/api/auth/oidc/login';
  if (!returnTo || !returnTo.startsWith('/')) return base;
  return `${base}?redirect=${encodeURIComponent(returnTo)}`;
}

export interface LocalUser {
  username: string;
  displayName?: string;
  role: 'viewer' | 'operator' | 'admin';
  createdAt: string;
  updatedAt: string;
}

/** fetchLocalUsers lists local accounts (admin only). */
export async function fetchLocalUsers(): Promise<LocalUser[]> {
  return request<LocalUser[]>('/api/auth/users');
}

/** createLocalUser adds a local account (admin only). */
export async function createLocalUser(input: {
  username: string;
  password: string;
  role: string;
  displayName?: string;
}): Promise<LocalUser> {
  return request<LocalUser>('/api/auth/users', { method: 'POST', body: JSON.stringify(input) });
}

/** updateLocalUser edits role/display name or resets the password (admin only). */
export async function updateLocalUser(
  username: string,
  patch: { password?: string; role?: string; displayName?: string }
): Promise<LocalUser> {
  return request<LocalUser>(`/api/auth/users/${encodeURIComponent(username)}`, {
    method: 'PUT',
    body: JSON.stringify(patch),
  });
}

/** deleteLocalUser removes a local account (admin only). */
export async function deleteLocalUser(username: string): Promise<void> {
  await request<{ success: boolean }>(`/api/auth/users/${encodeURIComponent(username)}`, {
    method: 'DELETE',
  });
}

/** changePassword updates the signed-in local user's password. */
export async function changePassword(currentPassword: string, newPassword: string): Promise<void> {
  await request<{ success: boolean }>('/api/auth/password', {
    method: 'POST',
    body: JSON.stringify({ currentPassword, newPassword }),
  });
}
