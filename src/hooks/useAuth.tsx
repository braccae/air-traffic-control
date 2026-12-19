import React, { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';
import {
  OPEN_SESSION,
  can as canRole,
  effectiveRole,
  type AuthRole,
  type AuthSession,
} from '../utils/authModel.ts';
import * as authClient from '../utils/authClient.ts';

export interface AuthContextValue {
  session: AuthSession;
  loading: boolean;
  error: string | null;
  role: AuthRole | null;
  can: (minimum: AuthRole) => boolean;
  refresh: () => Promise<void>;
  loginLocal: (username: string, password: string) => Promise<void>;
  bootstrap: (username: string, password: string, displayName?: string) => Promise<void>;
  logout: () => Promise<void>;
  clearError: () => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

function errorMessage(err: unknown): string {
  if (err instanceof Error && err.message) return err.message;
  return 'Authentication failed';
}

/** AuthProvider owns the session state for the whole application. */
export const AuthProvider: React.FC<{ children: React.ReactNode; initialSession?: AuthSession }> = ({
  children,
  initialSession,
}) => {
  const [session, setSession] = useState<AuthSession>(initialSession ?? OPEN_SESSION);
  const [loading, setLoading] = useState(!initialSession);
  const [error, setError] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      setSession(await authClient.fetchAuthSession());
      setError(null);
    } catch (err) {
      // Fail closed: an unreachable auth service must never be treated as an
      // authenticated session.
      setSession({ ...OPEN_SESSION, authenticated: false, authRequired: true, user: null });
      setError(errorMessage(err));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const loginLocal = useCallback(async (username: string, password: string) => {
    try {
      const next = await authClient.loginLocal(username, password);
      setSession(next);
      setError(null);
    } catch (err) {
      setError(errorMessage(err));
      throw err;
    }
  }, []);

  const bootstrap = useCallback(async (username: string, password: string, displayName?: string) => {
    try {
      const next = await authClient.bootstrapLocalAdmin(username, password, displayName);
      setSession(next);
      setError(null);
    } catch (err) {
      setError(errorMessage(err));
      throw err;
    }
  }, []);

  const logout = useCallback(async () => {
    await authClient.logout();
    await refresh();
  }, [refresh]);

  const clearError = useCallback(() => setError(null), []);

  const role = effectiveRole(session);
  const value = useMemo<AuthContextValue>(
    () => ({
      session,
      loading,
      error,
      role,
      can: (minimum: AuthRole) => canRole(role, minimum),
      refresh,
      loginLocal,
      bootstrap,
      logout,
      clearError,
    }),
    [session, loading, error, role, refresh, loginLocal, bootstrap, logout, clearError]
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
};

/**
 * useAuth reads the auth context. Components rendered outside a provider
 * (unit tests) get the open principal; the daemon still enforces the real
 * policy server-side.
 */
export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (ctx) return ctx;
  return {
    session: OPEN_SESSION,
    loading: false,
    error: null,
    role: 'admin',
    can: (minimum: AuthRole) => canRole('admin', minimum),
    refresh: async () => {},
    loginLocal: async () => {},
    bootstrap: async () => {},
    logout: async () => {},
    clearError: () => {},
  };
}
