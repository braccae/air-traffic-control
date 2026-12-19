import React from 'react';
import { useAuth } from '../hooks/useAuth.tsx';
import { needsLogin } from '../utils/authModel.ts';
import { LoginPage } from './LoginPage.tsx';

/**
 * AuthGate blocks the application until the daemon's session probe answers.
 * While the probe runs, nothing that could leak data is rendered. When auth is
 * required and no session exists, the login screen replaces the app.
 */
export const AuthGate: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const { session, loading, error, loginLocal, bootstrap } = useAuth();

  if (loading) {
    return (
      <div className="min-h-screen bg-[#080a16] text-[#dfe1fa] font-mono flex items-center justify-center">
        <div className="flex items-center gap-3 text-sm">
          <span className="material-symbols-outlined text-[#b0c9ff] animate-pulse">radar</span>
          <span>Contacting Air Traffic Control…</span>
        </div>
      </div>
    );
  }

  if (needsLogin(session)) {
    return (
      <LoginPage
        session={session}
        error={error}
        onLocalLogin={loginLocal}
        onBootstrap={bootstrap}
      />
    );
  }

  return <>{children}</>;
};
