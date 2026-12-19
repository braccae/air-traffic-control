/**
 * Pure auth/RBAC model shared by the login screen, the header and the
 * role-aware UI. The server is authoritative: these helpers only decide what
 * the UI shows, never what the API allows.
 */

export type AuthRole = 'viewer' | 'operator' | 'admin';

export const AUTH_ROLES: AuthRole[] = ['viewer', 'operator', 'admin'];

const ROLE_RANK: Record<AuthRole, number> = { viewer: 1, operator: 2, admin: 3 };

export interface AuthUser {
  username: string;
  displayName?: string;
  email?: string;
  role: AuthRole;
  method: string;
}

export interface AuthSession {
  authenticated: boolean;
  authRequired: boolean;
  user: AuthUser | null;
  oidcEnabled: boolean;
  localLoginEnabled: boolean;
  bootstrapAvailable: boolean;
}

/** The principal the UI assumes when the daemon has no auth configured. */
export const OPEN_SESSION: AuthSession = {
  authenticated: true,
  authRequired: false,
  user: { username: 'local', displayName: 'Local owner', role: 'admin', method: 'open' },
  oidcEnabled: false,
  localLoginEnabled: false,
  bootstrapAvailable: false,
};

/** isAuthRole narrows an unknown value to AuthRole. */
export function isAuthRole(value: unknown): value is AuthRole {
  return value === 'viewer' || value === 'operator' || value === 'admin';
}

/** roleRank orders roles; unknown roles rank below viewer (0). */
export function roleRank(role: string | null | undefined): number {
  return isAuthRole(role) ? ROLE_RANK[role] : 0;
}

/** can reports whether role satisfies the minimum required role. */
export function can(role: string | null | undefined, minimum: AuthRole): boolean {
  return roleRank(role) >= ROLE_RANK[minimum];
}

/** roleLabel is the human-readable role name. */
export function roleLabel(role: string | null | undefined): string {
  switch (role) {
    case 'admin':
      return 'Admin';
    case 'operator':
      return 'Operator';
    case 'viewer':
      return 'Viewer';
    default:
      return 'Unknown';
  }
}

/** methodLabel describes how the user signed in. */
export function methodLabel(method: string | null | undefined): string {
  switch (method) {
    case 'oidc':
      return 'SSO';
    case 'local':
      return 'LOCAL';
    case 'open':
      return 'OPEN';
    default:
      return 'SESSION';
  }
}

function asString(value: unknown, fallback = ''): string {
  return typeof value === 'string' ? value : fallback;
}

function asBool(value: unknown, fallback = false): boolean {
  return typeof value === 'boolean' ? value : fallback;
}

function parseUser(raw: unknown): AuthUser | null {
  if (!raw || typeof raw !== 'object') return null;
  const obj = raw as Record<string, unknown>;
  const username = asString(obj.username);
  if (!username) return null;
  return {
    username,
    displayName: asString(obj.displayName) || undefined,
    email: asString(obj.email) || undefined,
    role: isAuthRole(obj.role) ? obj.role : 'viewer',
    method: asString(obj.method, 'session'),
  };
}

/**
 * parseAuthSession defensively normalizes the daemon's /api/auth/session
 * payload. A malformed body fails closed (auth required, no user) instead of
 * silently granting access.
 */
export function parseAuthSession(raw: unknown): AuthSession {
  if (!raw || typeof raw !== 'object') {
    return { ...OPEN_SESSION, authenticated: false, authRequired: true, user: null };
  }
  const obj = raw as Record<string, unknown>;
  const authRequired = asBool(obj.authRequired, true);
  const user = parseUser(obj.user);
  return {
    authenticated: asBool(obj.authenticated, false) && user !== null,
    authRequired,
    user,
    oidcEnabled: asBool(obj.oidcEnabled),
    localLoginEnabled: asBool(obj.localLoginEnabled),
    bootstrapAvailable: asBool(obj.bootstrapAvailable),
  };
}

/** needsLogin reports whether the login screen must be shown. */
export function needsLogin(session: AuthSession): boolean {
  return session.authRequired && (!session.authenticated || session.user === null);
}

/** effectiveRole is the role the UI should use for gating. */
export function effectiveRole(session: AuthSession): AuthRole | null {
  if (!session.authRequired) return 'admin';
  return session.user?.role ?? null;
}
