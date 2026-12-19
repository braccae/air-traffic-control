import React, { useCallback, useEffect, useState } from 'react';
import type { GlobalSettingsPage } from '../types/index.ts';
import { GlobalSettingsPanel } from './GlobalSettingsPanel.tsx';
import { useAuth } from '../hooks/useAuth.tsx';
import {
  changePassword,
  createLocalUser,
  deleteLocalUser,
  fetchLocalUsers,
  updateLocalUser,
  type LocalUser,
} from '../utils/authClient.ts';
import { AUTH_ROLES, roleLabel } from '../utils/authModel.ts';

const AUTH_SETTINGS_ENDPOINT = '/api/settings/pages/auth/oidc';

const inputClass =
  'bg-[#0f1224] border border-[#383c54] rounded px-2 py-1 text-xs font-mono text-[#dfe1fa] placeholder-[#6b6f80] focus:outline-none focus:border-[#b0c9ff]';
const labelClass = 'block text-[10px] uppercase tracking-wider text-[#8d909b] mb-1 font-mono';
const smallButtonClass =
  'px-2 py-1 rounded text-[11px] font-mono font-bold bg-[#26293c] hover:bg-[#35384c] text-[#dfe1fa] border border-[#434750]/50 transition-colors cursor-pointer disabled:opacity-50';
const dangerButtonClass =
  'px-2 py-1 rounded text-[11px] font-mono font-bold bg-[#311c1c] hover:bg-[#432525] text-[#ffb4ab] border border-[#ffb4ab]/30 transition-colors cursor-pointer disabled:opacity-50';

function errorText(err: unknown): string {
  return err instanceof Error && err.message ? err.message : 'Request failed';
}

/** OIDC/RBAC settings form backed by the auth/oidc settings page. */
export const AuthSettingsPanel: React.FC = () => {
  const [page, setPage] = useState<GlobalSettingsPage | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await fetch(AUTH_SETTINGS_ENDPOINT);
      if (!res.ok) {
        throw new Error((await res.text().catch(() => '')) || `HTTP ${res.status}`);
      }
      setPage((await res.json()) as GlobalSettingsPage);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const save = useCallback(async (values: Record<string, unknown>) => {
    const res = await fetch(AUTH_SETTINGS_ENDPOINT, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ values }),
    });
    if (!res.ok) {
      throw new Error((await res.text().catch(() => '')) || `HTTP ${res.status}`);
    }
    const updated = (await res.json()) as GlobalSettingsPage;
    setPage(updated);
    return updated;
  }, []);

  if (loading) {
    return (
      <div className="p-3 rounded-lg bg-[#171a2d] border border-[#26293c] text-xs font-mono text-[#8d909b]">
        Loading authentication settings…
      </div>
    );
  }
  if (error) {
    return (
      <div role="alert" className="p-3 rounded-lg bg-[#311c1c] border border-[#ffb4ab]/30 text-xs font-mono text-[#ffb4ab] flex items-center justify-between gap-2">
        <span>{error}</span>
        <button type="button" onClick={load} className={smallButtonClass}>Retry</button>
      </div>
    );
  }
  if (!page) return null;
  return <GlobalSettingsPanel page={page} save={save} />;
};

/** Local accounts: the fallback login path and per-user role source. */
export const LocalUsersPanel: React.FC = () => {
  const { role } = useAuth();
  const isAdmin = role === 'admin';
  const [users, setUsers] = useState<LocalUser[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [newUser, setNewUser] = useState({ username: '', password: '', role: 'viewer', displayName: '' });
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    if (!isAdmin) {
      setLoading(false);
      return;
    }
    setLoading(true);
    setError(null);
    try {
      setUsers(await fetchLocalUsers());
    } catch (err) {
      setError(errorText(err));
    } finally {
      setLoading(false);
    }
  }, [isAdmin]);

  useEffect(() => {
    void load();
  }, [load]);

  const run = async (action: () => Promise<void>, successMessage: string) => {
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      await action();
      setNotice(successMessage);
      await load();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };

  if (!isAdmin) {
    return (
      <div className="p-3 rounded-lg bg-[#171a2d] border border-[#26293c] text-xs font-mono text-[#8d909b]">
        Local account management requires the admin role.
      </div>
    );
  }

  return (
    <section className="p-3 rounded-lg bg-[#171a2d] border border-[#26293c] flex flex-col gap-3">
      <header className="flex items-center justify-between gap-2">
        <div>
          <h3 className="text-sm font-bold text-[#dfe1fa] font-mono">Local Accounts</h3>
          <p className="text-[11px] text-[#8d909b]">
            Password login is the fallback when the identity provider is unavailable. Passwords are stored as bcrypt hashes only.
          </p>
        </div>
        <span className="material-symbols-outlined text-[#8cd6cb]">group</span>
      </header>

      {error && <div role="alert" className="text-xs font-mono text-[#ffb4ab]">{error}</div>}
      {notice && <div className="text-xs font-mono text-[#8cd6cb]">{notice}</div>}

      {loading ? (
        <div className="text-xs font-mono text-[#8d909b]">Loading accounts…</div>
      ) : (
        <table className="w-full text-left text-xs font-mono">
          <thead className="text-[10px] uppercase tracking-wider text-[#8d909b]">
            <tr>
              <th className="py-1 pr-2">User</th>
              <th className="py-1 pr-2">Role</th>
              <th className="py-1 pr-2">Updated</th>
              <th className="py-1">Actions</th>
            </tr>
          </thead>
          <tbody>
            {users.map((user) => (
              <tr key={user.username} className="border-t border-[#26293c]">
                <td className="py-1.5 pr-2">
                  <div className="text-[#dfe1fa]">{user.username}</div>
                  {user.displayName && <div className="text-[10px] text-[#8d909b]">{user.displayName}</div>}
                </td>
                <td className="py-1.5 pr-2">
                  <select
                    aria-label={`Role for ${user.username}`}
                    className={inputClass}
                    value={user.role}
                    disabled={busy}
                    onChange={(e) => {
                      const nextRole = e.target.value;
                      void run(
                        async () => {
                          await updateLocalUser(user.username, { role: nextRole });
                        },
                        `Role for ${user.username} updated`
                      );
                    }}
                  >
                    {AUTH_ROLES.map((r) => (
                      <option key={r} value={r}>{roleLabel(r)}</option>
                    ))}
                  </select>
                </td>
                <td className="py-1.5 pr-2 text-[10px] text-[#8d909b]">{user.updatedAt}</td>
                <td className="py-1.5">
                  <div className="flex items-center gap-1">
                    <button
                      type="button"
                      className={smallButtonClass}
                      disabled={busy}
                      onClick={() => {
                        const password = window.prompt(`New password for ${user.username} (min. 12 characters)`);
                        if (!password) return;
                        void run(
                          async () => {
                            await updateLocalUser(user.username, { password });
                          },
                          `Password reset for ${user.username}`
                        );
                      }}
                    >
                      Reset password
                    </button>
                    <button
                      type="button"
                      className={dangerButtonClass}
                      disabled={busy}
                      onClick={() => {
                        if (!window.confirm(`Delete local account ${user.username}?`)) return;
                        void run(
                          async () => {
                            await deleteLocalUser(user.username);
                          },
                          `Deleted ${user.username}`
                        );
                      }}
                    >
                      Delete
                    </button>
                  </div>
                </td>
              </tr>
            ))}
            {users.length === 0 && (
              <tr>
                <td colSpan={4} className="py-2 text-[#8d909b]">No local accounts yet.</td>
              </tr>
            )}
          </tbody>
        </table>
      )}

      <form
        className="grid grid-cols-1 md:grid-cols-5 gap-2 items-end border-t border-[#26293c] pt-3"
        onSubmit={(e) => {
          e.preventDefault();
          void run(
            async () => {
              await createLocalUser(newUser);
              setNewUser({ username: '', password: '', role: 'viewer', displayName: '' });
            },
            `Created ${newUser.username}`
          );
        }}
      >
        <div>
          <label className={labelClass} htmlFor="new-user-name">Username</label>
          <input
            id="new-user-name"
            className={`${inputClass} w-full`}
            value={newUser.username}
            onChange={(e) => setNewUser((u) => ({ ...u, username: e.target.value }))}
          />
        </div>
        <div>
          <label className={labelClass} htmlFor="new-user-display">Display name</label>
          <input
            id="new-user-display"
            className={`${inputClass} w-full`}
            value={newUser.displayName}
            onChange={(e) => setNewUser((u) => ({ ...u, displayName: e.target.value }))}
          />
        </div>
        <div>
          <label className={labelClass} htmlFor="new-user-password">Password</label>
          <input
            id="new-user-password"
            type="password"
            className={`${inputClass} w-full`}
            value={newUser.password}
            onChange={(e) => setNewUser((u) => ({ ...u, password: e.target.value }))}
          />
        </div>
        <div>
          <label className={labelClass} htmlFor="new-user-role">Role</label>
          <select
            id="new-user-role"
            className={`${inputClass} w-full`}
            value={newUser.role}
            onChange={(e) => setNewUser((u) => ({ ...u, role: e.target.value }))}
          >
            {AUTH_ROLES.map((r) => (
              <option key={r} value={r}>{roleLabel(r)}</option>
            ))}
          </select>
        </div>
        <button type="submit" className={smallButtonClass} disabled={busy}>
          Add account
        </button>
      </form>
    </section>
  );
};

/** Change the signed-in local account's password. */
export const ChangePasswordPanel: React.FC = () => {
  const { session } = useAuth();
  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  const [confirm, setConfirm] = useState('');
  const [message, setMessage] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  if (session.user?.method !== 'local') {
    return null;
  }

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setMessage(null);
    if (next !== confirm) {
      setError('The new passwords do not match.');
      return;
    }
    setBusy(true);
    try {
      await changePassword(current, next);
      setMessage('Password updated.');
      setCurrent('');
      setNext('');
      setConfirm('');
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="p-3 rounded-lg bg-[#171a2d] border border-[#26293c]">
      <h3 className="text-sm font-bold text-[#dfe1fa] font-mono mb-2">Change My Password</h3>
      <form className="grid grid-cols-1 md:grid-cols-4 gap-2 items-end" onSubmit={submit}>
        <div>
          <label className={labelClass} htmlFor="pw-current">Current</label>
          <input id="pw-current" type="password" className={`${inputClass} w-full`} value={current} onChange={(e) => setCurrent(e.target.value)} />
        </div>
        <div>
          <label className={labelClass} htmlFor="pw-new">New</label>
          <input id="pw-new" type="password" className={`${inputClass} w-full`} value={next} onChange={(e) => setNext(e.target.value)} />
        </div>
        <div>
          <label className={labelClass} htmlFor="pw-confirm">Confirm</label>
          <input id="pw-confirm" type="password" className={`${inputClass} w-full`} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
        </div>
        <button type="submit" className={smallButtonClass} disabled={busy}>Update password</button>
      </form>
      {error && <div role="alert" className="text-xs font-mono text-[#ffb4ab] mt-2">{error}</div>}
      {message && <div className="text-xs font-mono text-[#8cd6cb] mt-2">{message}</div>}
    </section>
  );
};

/** Datacenter settings page for authentication, RBAC and local accounts. */
export const DatacenterAuthPage: React.FC = () => {
  return (
    <div className="flex flex-col gap-3">
      <AuthSettingsPanel />
      <LocalUsersPanel />
      <ChangePasswordPanel />
    </div>
  );
};

export default DatacenterAuthPage;
