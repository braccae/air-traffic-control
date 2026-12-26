import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useAuth } from '../hooks/useAuth.tsx';
import type { BmcHost } from './BmcView.tsx';
import {
  ALLOWED_SOL_CIPHER_SUITES, DEFAULT_SOL_CIPHER_SUITE, DEFAULT_SOL_MAX_SESSIONS, DEFAULT_SOL_PORT,
  appendSolOutput, buildSolConnectFrame, buildSolWebSocketUrl, closeSolSession, formatSolEndpoint,
  listSolSessions, parseSolServerFrame, sanitizeSolDisplayText, validateSolConnectInput,
  type SolConnectionState, type SolFetcher, type SolSessionsResponse,
} from '../utils/solConsole.ts';

export interface SolConsolePanelProps {
  hosts?: BmcHost[];
  isAdmin?: boolean;
  initialSessions?: SolSessionsResponse;
  initialConnectionState?: SolConnectionState;
  initialOutput?: string;
  initialError?: string;
  fetcher?: SolFetcher;
}

const EMPTY_SESSIONS: SolSessionsResponse = { sessions: [], count: 0, limit: DEFAULT_SOL_MAX_SESSIONS };
const STATUS_BADGE: Record<SolConnectionState, string> = {
  disconnected: 'bg-[#1a1d2b] text-[#8d909b] border-[#26293c]',
  connecting: 'bg-[#3a2a12] text-[#ffd580] border-[#ffd580]/30',
  connected: 'bg-[#16351f] text-[#7ee787] border-[#7ee787]/30',
};
const INPUT_CLS =
  'w-full rounded bg-[#1a1d2b] border border-[#26293c] px-2.5 py-1.5 text-xs font-mono text-[#dfe1fa] placeholder-[#8d909b]/60 focus:outline-none focus:border-[#b0c9ff] disabled:opacity-50';
const BTN_CLS =
  'px-2.5 py-1 rounded text-[10px] font-mono border border-[#26293c] bg-[#1a1d2b] text-[#dfe1fa] hover:border-[#b0c9ff]/50 hover:text-[#b0c9ff] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors';
const DANGER_BTN_CLS =
  'px-2 py-0.5 rounded text-[10px] font-mono border border-[#ff8080]/35 bg-[#311c1c] text-[#ff8080] hover:bg-[#3f2323] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors';

function safeSendClose(ws: WebSocket | null): void {
  if (!ws) return;
  try {
    if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'close' }));
    if (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING) ws.close();
  } catch { /* ignore teardown errors */ }
}

/**
 * Browser IPMI Serial-over-LAN (SOL) console panel (Item 311, Increment 3).
 * SSR-safe: never touches `window`, `document`, `WebSocket`, or `fetch` during render.
 * Passwords travel once in the initial WebSocket JSON frame and are cleared right after send.
 */
export const SolConsolePanel: React.FC<SolConsolePanelProps> = ({
  hosts = [], isAdmin, initialSessions, initialConnectionState = 'disconnected',
  initialOutput = '', initialError = '', fetcher,
}) => {
  const auth = useAuth();
  const allowed = isAdmin ?? auth.can('admin');

  const [sessions, setSessions] = useState<SolSessionsResponse>(() => initialSessions ?? EMPTY_SESSIONS);
  const [sessionsLoading, setSessionsLoading] = useState(false);
  const [sessionsError, setSessionsError] = useState('');
  const [confirmCloseId, setConfirmCloseId] = useState('');
  const [closingId, setClosingId] = useState('');

  const [hostPick, setHostPick] = useState('');
  const [host, setHost] = useState('');
  const [portText, setPortText] = useState(String(DEFAULT_SOL_PORT));
  const [username, setUsername] = useState('');
  const [cipherSuite, setCipherSuite] = useState<number>(DEFAULT_SOL_CIPHER_SUITE);
  const [password, setPassword] = useState('');

  const [connectionState, setConnectionState] = useState<SolConnectionState>(initialConnectionState);
  const [activeSessionId, setActiveSessionId] = useState('');
  const [output, setOutput] = useState(initialOutput);
  const [error, setError] = useState(initialError);
  const [commandInput, setCommandInput] = useState('');

  const wsRef = useRef<WebSocket | null>(null);
  const sessionsSeqRef = useRef(0);
  const mountedRef = useRef(true);
  const outputRef = useRef<HTMLPreElement | null>(null);

  const refreshSessions = useCallback(async () => {
    if (!allowed) return;
    const seq = ++sessionsSeqRef.current;
    setSessionsLoading(true);
    const result = await listSolSessions(fetcher);
    if (!mountedRef.current || seq !== sessionsSeqRef.current) return;
    setSessionsLoading(false);
    if (!result.ok) { setSessionsError(result.error); return; }
    setSessions(result.data);
    setSessionsError('');
  }, [allowed, fetcher]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      safeSendClose(wsRef.current);
      wsRef.current = null;
    };
  }, []);

  useEffect(() => {
    if (allowed && initialSessions === undefined) void refreshSessions();
  }, [allowed, initialSessions, refreshSessions]);

  useEffect(() => {
    if (outputRef.current) outputRef.current.scrollTop = outputRef.current.scrollHeight;
  }, [output]);

  const sendData = useCallback((chunk: string): boolean => {
    const ws = wsRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN) { setError('SOL console is not connected'); return false; }
    try { ws.send(JSON.stringify({ type: 'data', data: chunk })); return true; }
    catch { setError('Failed to send console input'); return false; }
  }, []);

  const handleDisconnect = useCallback(() => {
    const ws = wsRef.current;
    wsRef.current = null;
    safeSendClose(ws);
    setConnectionState('disconnected');
    setActiveSessionId('');
    void refreshSessions();
  }, [refreshSessions]);

  const handleCloseSession = useCallback(async (id: string) => {
    setClosingId(id);
    setSessionsError('');
    const result = await closeSolSession(id, fetcher);
    if (!mountedRef.current) return;
    setClosingId('');
    setConfirmCloseId('');
    if (!result.ok) { setSessionsError(result.error); return; }
    if (id === activeSessionId) {
      const ws = wsRef.current;
      wsRef.current = null;
      safeSendClose(ws);
      setConnectionState('disconnected');
      setActiveSessionId('');
    }
    void refreshSessions();
  }, [activeSessionId, fetcher, refreshSessions]);

  const handleConnect = (event: React.FormEvent) => {
    event.preventDefault();
    if (!allowed || connectionState !== 'disconnected') return;
    const trimmedPort = portText.trim();
    const validated = validateSolConnectInput({
      host, port: trimmedPort === '' ? NaN : Number(trimmedPort), username, cipherSuite, password,
    });
    if (!validated.ok) { setError(validated.error); return; }

    safeSendClose(wsRef.current);
    wsRef.current = null;
    setError('');
    setConnectionState('connecting');

    let ws: WebSocket;
    try { ws = new WebSocket(buildSolWebSocketUrl(window.location)); }
    catch { setConnectionState('disconnected'); setError('Unable to open SOL WebSocket connection'); return; }
    wsRef.current = ws;

    const connectFrame = buildSolConnectFrame(validated.value);
    ws.addEventListener('open', () => {
      if (wsRef.current !== ws) { safeSendClose(ws); return; }
      try { ws.send(JSON.stringify(connectFrame)); }
      catch { setError('Failed to send SOL connect frame'); safeSendClose(ws); return; }
      finally {
        // Clear password immediately after sending the initial frame.
        setPassword('');
        if ('password' in connectFrame) connectFrame.password = '';
      }
    });
    ws.addEventListener('message', (msg: MessageEvent) => {
      if (!mountedRef.current || wsRef.current !== ws || typeof msg.data !== 'string') return;
      const frame = parseSolServerFrame(msg.data);
      if (!frame) return;
      if (frame.type === 'connected') {
        setConnectionState('connected');
        setActiveSessionId(frame.sessionId);
        setError('');
        void refreshSessions();
      } else if (frame.type === 'data') {
        setOutput(prev => appendSolOutput(prev, frame.data));
      } else if (frame.type === 'error') {
        setError(frame.error);
      } else if (frame.type === 'exit') {
        setConnectionState('disconnected');
        setActiveSessionId('');
        if (frame.error) setError(frame.error);
        void refreshSessions();
      }
    });
    ws.addEventListener('error', () => {
      if (mountedRef.current && wsRef.current === ws) setError('SOL WebSocket connection error');
    });
    ws.addEventListener('close', () => {
      if (!mountedRef.current || wsRef.current !== ws) return;
      wsRef.current = null;
      setConnectionState('disconnected');
      setActiveSessionId('');
      void refreshSessions();
    });
  };

  const handleSendCommand = (event: React.FormEvent) => {
    event.preventDefault();
    if (connectionState === 'connected' && sendData(`${commandInput}\r`)) setCommandInput('');
  };

  const isConnected = connectionState === 'connected';
  const isActive = connectionState === 'connecting' || isConnected;

  return (
    <section data-testid="sol-console-panel" className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[18px] text-[#b0c9ff]">terminal</span>
          <h2 className="text-xs font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">IPMI Serial-over-LAN Console</h2>
          {allowed && (
            <span data-testid="sol-connection-status" data-state={connectionState} className={`px-2 py-0.5 rounded text-[10px] font-mono font-bold uppercase border ${STATUS_BADGE[connectionState]}`}>
              {connectionState}
            </span>
          )}
        </div>
        {allowed && (
          <span data-testid="sol-sessions-count" className="px-2 py-0.5 rounded text-[10px] font-mono bg-[#1a1d2b] text-[#b0c9ff] border border-[#26293c]">
            {sessions.count} / {sessions.limit} active
          </span>
        )}
      </div>

      {!allowed ? (
        <div data-testid="sol-admin-gate" role="note" className="rounded bg-[#1a1d2b] border border-[#ffd580]/30 p-3 text-xs font-mono text-[#ffd580] flex items-center gap-2">
          <span className="material-symbols-outlined text-[16px]">lock</span>
          <span>Read-only view: IPMI SOL console access and session management require the <strong className="text-[#dfe1fa]">admin</strong> role.</span>
        </div>
      ) : (
        <>
          <div data-testid="sol-sessions-card" className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-[11px] font-mono font-bold text-[#dfe1fa] uppercase tracking-wider">Active SOL Sessions</span>
              <button type="button" data-testid="sol-sessions-refresh" disabled={sessionsLoading} onClick={() => void refreshSessions()} className={BTN_CLS}>
                {sessionsLoading ? 'Refreshing…' : 'Refresh'}
              </button>
            </div>
            {sessionsError && (
              <div data-testid="sol-sessions-error" role="alert" className="rounded bg-[#311c1c] border border-[#ff8080]/30 px-2.5 py-1.5 text-[11px] font-mono text-[#ff8080]">{sessionsError}</div>
            )}
            {sessions.sessions.length === 0 ? (
              <div className="text-[11px] font-mono text-[#8d909b] py-1">No active SOL sessions.</div>
            ) : (
              <div className="overflow-x-auto rounded border border-[#26293c]">
                <table className="w-full text-left border-collapse font-mono text-[11px]">
                  <thead>
                    <tr className="bg-[#121528] text-[#8d909b] text-[9px] uppercase border-b border-[#26293c]">
                      <th className="py-1.5 px-2">Target</th><th className="py-1.5 px-2">Username</th>
                      <th className="py-1.5 px-2">Started by</th><th className="py-1.5 px-2">Started at</th>
                      <th className="py-1.5 px-2 text-right">Action</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[#26293c]/60">
                    {sessions.sessions.map(session => {
                      const confirming = confirmCloseId === session.id;
                      const pending = closingId === session.id;
                      return (
                        <tr key={session.id} data-testid="sol-session-row">
                          <td className="py-1.5 px-2 text-[#dfe1fa]">{formatSolEndpoint(session.host, session.port)}</td>
                          <td className="py-1.5 px-2 text-[#c3c6d2]">{session.username}</td>
                          <td className="py-1.5 px-2 text-[#b0c9ff]">{session.startedBy || '—'}</td>
                          <td className="py-1.5 px-2 text-[#8d909b]">{session.startedAt || '—'}</td>
                          <td className="py-1.5 px-2 text-right">
                            {confirming ? (
                              <span className="inline-flex items-center gap-1">
                                <button type="button" data-testid="sol-session-confirm-close" disabled={pending} onClick={() => void handleCloseSession(session.id)} className={DANGER_BTN_CLS}>
                                  {pending ? 'Closing…' : 'Confirm'}
                                </button>
                                <button type="button" disabled={pending} onClick={() => setConfirmCloseId('')} className={BTN_CLS}>Cancel</button>
                              </span>
                            ) : (
                              <button type="button" data-testid="sol-session-close" disabled={pending} onClick={() => setConfirmCloseId(session.id)} className={DANGER_BTN_CLS}>Close</button>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <form data-testid="sol-connect-form" onSubmit={handleConnect} className="rounded bg-[#171a2d] border border-[#26293c] p-3 flex flex-col gap-2.5">
            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-6 gap-2">
              <label className="flex flex-col gap-1 text-[10px] font-mono text-[#8d909b]">
                <span>Quick-pick host</span>
                <select data-testid="sol-host-select" value={hostPick} disabled={isActive} onChange={e => { setHostPick(e.target.value); if (e.target.value) setHost(e.target.value); }} className={INPUT_CLS}>
                  <option value="">Manual entry…</option>
                  {hosts.map(item => <option key={item.hostId} value={item.hostname}>{item.hostname}</option>)}
                </select>
              </label>
              <label className="flex flex-col gap-1 text-[10px] font-mono text-[#8d909b]">
                <span>BMC Host</span>
                <input data-testid="sol-host-input" type="text" value={host} disabled={isActive} onChange={e => setHost(e.target.value)} placeholder="192.168.1.20" className={INPUT_CLS} />
              </label>
              <label className="flex flex-col gap-1 text-[10px] font-mono text-[#8d909b]">
                <span>Port</span>
                <input data-testid="sol-port-input" type="number" min={1} max={65535} value={portText} disabled={isActive} onChange={e => setPortText(e.target.value)} className={INPUT_CLS} />
              </label>
              <label className="flex flex-col gap-1 text-[10px] font-mono text-[#8d909b]">
                <span>Username</span>
                <input data-testid="sol-username-input" type="text" value={username} disabled={isActive} onChange={e => setUsername(e.target.value)} placeholder="ADMIN" className={INPUT_CLS} />
              </label>
              <label className="flex flex-col gap-1 text-[10px] font-mono text-[#8d909b]">
                <span>Cipher Suite</span>
                <select data-testid="sol-cipher-select" value={cipherSuite} disabled={isActive} onChange={e => setCipherSuite(Number(e.target.value))} className={INPUT_CLS}>
                  {ALLOWED_SOL_CIPHER_SUITES.map(suite => <option key={suite} value={suite}>{suite === 17 ? '17 (recommended)' : '3 (legacy)'}</option>)}
                </select>
              </label>
              <label className="flex flex-col gap-1 text-[10px] font-mono text-[#8d909b]">
                <span>Password</span>
                <input data-testid="sol-password-input" type="password" autoComplete="off" value={password} disabled={isActive} onChange={e => setPassword(e.target.value)} placeholder="BMC password" className={INPUT_CLS} />
              </label>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              <p className="text-[10px] font-mono text-[#8d909b]">
                Password is sent once in the initial WebSocket JSON frame (never in URL query strings, localStorage, or session list) and cleared immediately after sending.
              </p>
              <div className="flex items-center gap-1.5">
                <button type="submit" data-testid="sol-connect-button" disabled={isActive} className="px-3 py-1 rounded text-[10px] font-mono font-bold border border-[#7ee787]/40 bg-[#16351f] text-[#7ee787] hover:bg-[#1d4529] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors">
                  {connectionState === 'connecting' ? 'Connecting…' : 'Connect'}
                </button>
                <button type="button" data-testid="sol-disconnect-button" disabled={!isActive} onClick={handleDisconnect} className={`${DANGER_BTN_CLS} px-2.5 py-1`}>Disconnect</button>
              </div>
            </div>
          </form>

          {error && (
            <div data-testid="sol-error" role="alert" className="rounded bg-[#311c1c] border border-[#ff8080]/30 px-3 py-2 text-xs font-mono text-[#ff8080] flex items-center gap-2">
              <span className="material-symbols-outlined text-[16px]">error</span>
              <span>{error}</span>
            </div>
          )}

          <div className="rounded bg-[#1a1d2b] border border-[#26293c] p-3 flex flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-1.5">
                <button type="button" data-testid="sol-key-enter" disabled={!isConnected} onClick={() => void sendData('\r')} className={BTN_CLS}>Enter</button>
                <button type="button" data-testid="sol-key-ctrl-c" disabled={!isConnected} onClick={() => void sendData('\x03')} className={BTN_CLS}>Ctrl+C</button>
                <button type="button" data-testid="sol-key-ctrl-d" disabled={!isConnected} onClick={() => void sendData('\x04')} className={BTN_CLS}>Ctrl+D</button>
              </div>
              <button type="button" data-testid="sol-clear-button" onClick={() => setOutput('')} className={BTN_CLS}>Clear output</button>
            </div>
            <pre ref={outputRef} data-testid="sol-output" className="h-64 overflow-y-auto overflow-x-auto whitespace-pre-wrap break-words rounded bg-[#121528] border border-[#26293c] p-3 text-[11px] font-mono text-[#dfe1fa]">
              {sanitizeSolDisplayText(output)}
            </pre>
            <form onSubmit={handleSendCommand} className="flex items-center gap-2">
              <input data-testid="sol-input" type="text" value={commandInput} disabled={!isConnected} onChange={e => setCommandInput(e.target.value)} placeholder={isConnected ? 'Type command and press Send…' : 'Connect to send input'} className={INPUT_CLS} />
              <button type="submit" data-testid="sol-send-button" disabled={!isConnected} className="px-3 py-1.5 rounded text-[10px] font-mono font-bold border border-[#b0c9ff]/40 bg-[#1a1d2b] text-[#b0c9ff] hover:bg-[#26293c] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer transition-colors">
                Send
              </button>
            </form>
          </div>
        </>
      )}
    </section>
  );
};

export default SolConsolePanel;
