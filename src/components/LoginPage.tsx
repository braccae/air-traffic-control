import React, { useState } from 'react';
import { oidcLoginURL } from '../utils/authClient.ts';
import type { AuthSession } from '../utils/authModel.ts';

export interface LoginPageProps {
  session: AuthSession;
  /** Error reported by the auth provider (login failed, daemon error, ...). */
  error?: string | null;
  onLocalLogin?: (username: string, password: string) => Promise<void>;
  onBootstrap?: (username: string, password: string, displayName?: string) => Promise<void>;
}

function readAuthErrorFromLocation(): string | null {
  if (typeof window === 'undefined') return null;
  try {
    return new URLSearchParams(window.location.search).get('authError');
  } catch {
    return null;
  }
}

function returnToFromLocation(): string {
  if (typeof window === 'undefined') return '/';
  return `${window.location.pathname}${window.location.hash}`;
}

const inputClass =
  'w-full bg-[#0f1224] border border-[#383c54] rounded px-3 py-2 text-sm font-mono text-[#dfe1fa] placeholder-[#6b6f80] focus:outline-none focus:border-[#b0c9ff] transition-colors';
const labelClass = 'block text-[11px] uppercase tracking-wider text-[#8d909b] mb-1 font-mono';
const primaryButtonClass =
  'w-full flex items-center justify-center gap-2 px-3 py-2 rounded bg-[#b0c9ff] text-[#002e68] hover:bg-[#d8e2ff] font-bold text-sm font-mono transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed';

/**
 * Full-screen login for OIDC single sign-on and the local password fallback
 * (including the loopback-only first-run admin setup). It mirrors the app's
 * dark, mono-spaced cockpit styling.
 */
export const LoginPage: React.FC<LoginPageProps> = ({ session, error, onLocalLogin, onBootstrap }) => {
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [busy, setBusy] = useState(false);
  const [localError, setLocalError] = useState<string | null>(null);

  const queryError = readAuthErrorFromLocation();
  const shownError = localError || error || queryError;
  const bootstrapMode = session.bootstrapAvailable;
  const showLocalForm = session.localLoginEnabled && !bootstrapMode;

  const submitLocal = async (e: React.FormEvent) => {
    e.preventDefault();
    setLocalError(null);
    if (!username.trim() || !password) {
      setLocalError('Username and password are required.');
      return;
    }
    setBusy(true);
    try {
      await onLocalLogin?.(username.trim(), password);
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Login failed');
    } finally {
      setBusy(false);
    }
  };

  const submitBootstrap = async (e: React.FormEvent) => {
    e.preventDefault();
    setLocalError(null);
    if (!username.trim()) {
      setLocalError('Choose an administrator username.');
      return;
    }
    if (password.length < 12) {
      setLocalError('The password must be at least 12 characters.');
      return;
    }
    if (password !== confirm) {
      setLocalError('The passwords do not match.');
      return;
    }
    setBusy(true);
    try {
      await onBootstrap?.(username.trim(), password, displayName.trim() || undefined);
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : 'Account creation failed');
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="min-h-screen bg-[#080a16] text-[#dfe1fa] font-mono flex items-center justify-center px-4 py-10">
      <div className="w-full max-w-md">
        {/* Brand */}
        <div className="flex items-center gap-3 mb-6 justify-center">
          <span className="material-symbols-outlined text-[#b0c9ff] text-[32px]">radar</span>
          <div>
            <h1 className="text-lg font-bold tracking-wider text-[#dfe1fa]">AIR TRAFFIC CONTROL</h1>
            <p className="text-[11px] text-[#8d909b]">Homelab &amp; datacenter cockpit</p>
          </div>
        </div>

        <div className="bg-[#121528] border border-[#383c54] rounded-lg shadow-[0_10px_40px_rgba(0,0,0,0.45)] p-6">
          <h2 className="text-sm font-bold text-[#dfe1fa] mb-1">
            {bootstrapMode ? 'First-run administrator setup' : 'Sign in'}
          </h2>
          <p className="text-[11px] text-[#8d909b] mb-4">
            {bootstrapMode
              ? 'No local account exists yet. Create the administrator account for this daemon.'
              : 'Use single sign-on or your local fallback account.'}
          </p>

          {shownError && (
            <div
              role="alert"
              className="mb-4 px-3 py-2 rounded bg-[#311c1c] border border-[#ffb4ab]/30 text-[#ffb4ab] text-xs"
            >
              {shownError}
            </div>
          )}

          {session.oidcEnabled && !bootstrapMode && (
            <div className="mb-4">
              <a
                href={oidcLoginURL(returnToFromLocation())}
                className="w-full flex items-center justify-center gap-2 px-3 py-2 rounded bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] font-semibold text-sm border border-[#434750]/60 transition-colors"
              >
                <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">passkey</span>
                Sign in with SSO
              </a>
              {showLocalForm && (
                <div className="flex items-center gap-2 my-4">
                  <div className="h-px flex-1 bg-[#26293c]" />
                  <span className="text-[10px] uppercase tracking-wider text-[#6b6f80]">or local fallback</span>
                  <div className="h-px flex-1 bg-[#26293c]" />
                </div>
              )}
            </div>
          )}

          {bootstrapMode && (
            <form onSubmit={submitBootstrap} className="flex flex-col gap-3">
              <div>
                <label className={labelClass} htmlFor="bootstrap-username">Administrator username</label>
                <input
                  id="bootstrap-username"
                  className={inputClass}
                  value={username}
                  autoComplete="username"
                  placeholder="admin"
                  onChange={(e) => setUsername(e.target.value)}
                />
              </div>
              <div>
                <label className={labelClass} htmlFor="bootstrap-display">Display name (optional)</label>
                <input
                  id="bootstrap-display"
                  className={inputClass}
                  value={displayName}
                  placeholder="Local Administrator"
                  onChange={(e) => setDisplayName(e.target.value)}
                />
              </div>
              <div>
                <label className={labelClass} htmlFor="bootstrap-password">Password (min. 12 characters)</label>
                <input
                  id="bootstrap-password"
                  className={inputClass}
                  type="password"
                  value={password}
                  autoComplete="new-password"
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
              <div>
                <label className={labelClass} htmlFor="bootstrap-confirm">Confirm password</label>
                <input
                  id="bootstrap-confirm"
                  className={inputClass}
                  type="password"
                  value={confirm}
                  autoComplete="new-password"
                  onChange={(e) => setConfirm(e.target.value)}
                />
              </div>
              <button type="submit" className={primaryButtonClass} disabled={busy}>
                <span className="material-symbols-outlined text-[18px]">admin_panel_settings</span>
                {busy ? 'Creating account…' : 'Create administrator account'}
              </button>
              <p className="text-[10px] text-[#6b6f80] leading-relaxed">
                First-run setup is only offered to requests over loopback. For a remote host set
                ATC_ADMIN_PASSWORD on the daemon instead.
              </p>
            </form>
          )}

          {showLocalForm && (
            <form onSubmit={submitLocal} className="flex flex-col gap-3">
              <div>
                <label className={labelClass} htmlFor="login-username">Username</label>
                <input
                  id="login-username"
                  className={inputClass}
                  value={username}
                  autoComplete="username"
                  onChange={(e) => setUsername(e.target.value)}
                />
              </div>
              <div>
                <label className={labelClass} htmlFor="login-password">Password</label>
                <input
                  id="login-password"
                  className={inputClass}
                  type="password"
                  value={password}
                  autoComplete="current-password"
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
              <button type="submit" className={primaryButtonClass} disabled={busy}>
                <span className="material-symbols-outlined text-[18px]">login</span>
                {busy ? 'Signing in…' : 'Sign in'}
              </button>
            </form>
          )}

          {!bootstrapMode && !showLocalForm && !session.oidcEnabled && (
            <div className="mt-2 px-3 py-2 rounded bg-[#1c1f33] border border-[#383c54] text-xs text-[#c3c6d2] leading-relaxed">
              Authentication is required but no login method is configured. Set{' '}
              <code className="text-[#8cd6cb]">ATC_ADMIN_PASSWORD</code> on the daemon host, or enable
              OIDC and/or the local fallback in the authentication settings.
            </div>
          )}
        </div>

        <p className="text-center text-[10px] text-[#6b6f80] mt-4">
          Sessions are server-side and expire automatically. Failed logins are rate limited.
        </p>
      </div>
    </div>
  );
};

export default LoginPage;
