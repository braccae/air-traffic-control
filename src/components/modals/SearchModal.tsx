import React, { useState, useEffect, useRef } from 'react';
import type { GlobalTaskItem, NodeItem } from '../../types/index.ts';
import { filterNodesBySearchQuery } from '../../utils/navigationViewModel.ts';
import {
  filterTasksBySearchQuery,
  globalResultAction,
  groupSearchResults,
  searchGlobal,
  type GlobalSearchResult,
  type SearchTargetTab,
} from '../../utils/searchApi.ts';

interface SearchModalProps {
  isOpen: boolean;
  onClose: () => void;
  nodes: NodeItem[];
  onSelectNode: (node: NodeItem, targetTab?: SearchTargetTab | null) => void;
  onOpenPlaybook: () => void;
  onOpenPlaybookEditor?: () => void;
  onOpenTerminal: () => void;
  tasks?: GlobalTaskItem[];
  onOpenTask?: (task: GlobalTaskItem) => void;
}

/** Wait this long after the last keystroke before asking the daemon. */
const REMOTE_SEARCH_DEBOUNCE_MS = 200;

/** Icon per result kind, mirroring the backend search kinds. */
const RESULT_ICONS: Record<GlobalSearchResult['kind'], string> = {
  host: 'dns',
  container: 'deployed_code',
  vm: 'computer',
  ip: 'lan',
};

/** Status icon and color per task status, matching the execution log's palette. */
const TASK_STATUS_META: Record<GlobalTaskItem['status'], { icon: string; color: string }> = {
  RUNNING: { icon: 'progress_activity', color: 'text-[#b0c9ff] animate-spin' },
  OK: { icon: 'check_circle', color: 'text-[#8cd6cb]' },
  FAILED: { icon: 'error', color: 'text-[#ffb4ab]' },
};

export const SearchModal: React.FC<SearchModalProps> = ({
  isOpen,
  onClose,
  nodes,
  onSelectNode,
  onOpenPlaybook,
  onOpenPlaybookEditor,
  onOpenTerminal,
  tasks = [],
  onOpenTask,
}) => {
  const [query, setQuery] = useState('');
  const [remoteResults, setRemoteResults] = useState<GlobalSearchResult[]>([]);
  const inputRef = useRef<HTMLInputElement>(null);
  // Only the newest request may write results: every keystroke, close and
  // clear bumps the sequence, so a slower older response is dropped.
  const searchSeq = useRef(0);
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    if (isOpen) {
      setTimeout(() => inputRef.current?.focus(), 50);
    }
  }, [isOpen]);

  useEffect(() => {
    const trimmed = query.trim();
    const seq = ++searchSeq.current;
    if (!isOpen || !trimmed) {
      if (debounceRef.current) {
        clearTimeout(debounceRef.current);
        debounceRef.current = null;
      }
      setRemoteResults([]);
      return;
    }

    debounceRef.current = setTimeout(() => {
      debounceRef.current = null;
      void searchGlobal(trimmed)
        .then(res => {
          if (seq !== searchSeq.current) return; // stale, closed or cleared
          if (!res.success || !res.data) {
            setRemoteResults([]); // quiet fallback: local filtering still works
            return;
          }
          setRemoteResults(Array.isArray(res.data.results) ? res.data.results : []);
        })
        .catch(() => {
          if (seq === searchSeq.current) setRemoteResults([]);
        });
    }, REMOTE_SEARCH_DEBOUNCE_MS);

    return () => {
      searchSeq.current += 1;
      if (debounceRef.current) {
        clearTimeout(debounceRef.current);
        debounceRef.current = null;
      }
    };
  }, [isOpen, query]);

  if (!isOpen) return null;

  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center pt-20 bg-black/70 backdrop-blur-xs p-4">
      <div className="w-full max-w-lg bg-[#0a0d1f] rounded-lg shadow-2xl border border-[#313447] overflow-hidden">
        {/* Search Input bar */}
        <div className="p-3 bg-[#171a2d] flex items-center gap-2 border-b border-[#26293c]">
          <span className="material-symbols-outlined text-[#8d909b] text-[18px]">search</span>
          <input
            ref={inputRef}
            type="text"
            value={query}
            onChange={e => setQuery(e.target.value)}
            placeholder="Search hosts, playbooks, vars, containers, IP..."
            className="flex-1 bg-transparent border-none outline-none font-mono text-xs text-[#dfe1fa] focus:ring-0"
          />
          <kbd className="font-mono text-[10px] bg-[#26293c] text-[#8d909b] px-1.5 py-0.5 rounded border border-[#434750]/50">
            ESC
          </kbd>
        </div>

        <SearchModalResults
          query={query}
          nodes={nodes}
          remoteResults={remoteResults}
          tasks={tasks}
          onOpenTask={onOpenTask}
          onSelectNode={onSelectNode}
          onClose={onClose}
          onOpenPlaybook={onOpenPlaybook}
          onOpenPlaybookEditor={onOpenPlaybookEditor}
          onOpenTerminal={onOpenTerminal}
        />
      </div>
    </div>
  );
};

export interface SearchModalResultsProps {
  query: string;
  nodes: NodeItem[];
  remoteResults?: GlobalSearchResult[];
  tasks?: GlobalTaskItem[];
  onOpenTask?: (task: GlobalTaskItem) => void;
  onSelectNode: (node: NodeItem, targetTab?: SearchTargetTab | null) => void;
  onClose: () => void;
  onOpenPlaybook: () => void;
  onOpenPlaybookEditor?: () => void;
  onOpenTerminal: () => void;
}

/**
 * The modal's result body, pure in its props so SSR tests can render it with a
 * typed query and remote hits (there is no DOM to type into in this repo).
 */
export const SearchModalResults: React.FC<SearchModalResultsProps> = ({
  query,
  nodes,
  remoteResults = [],
  tasks = [],
  onOpenTask,
  onSelectNode,
  onClose,
  onOpenPlaybook,
  onOpenPlaybookEditor,
  onOpenTerminal,
}) => {
  const filteredNodes = filterNodesBySearchQuery(nodes, query);

  const remoteGroups = query.trim() ? groupSearchResults(remoteResults) : [];

  // Work items come from the task list App already loaded; match them locally
  // and only once the user typed something.
  const taskHits = query.trim() ? filterTasksBySearchQuery(tasks, query) : [];

  const playbooks = [
    { title: 'site.yml', subtext: 'Full cluster orchestration and service deployment', action: onOpenPlaybook },
    { title: 'security-hardening.yml', subtext: 'NFTables firewall, SSH strict MFA, rootless podman policies', action: onOpenPlaybook },
    { title: 'tailscale-status.yml', subtext: 'Verify mesh routing & exit advertisement across peers', action: onOpenPlaybook },
    { title: 'podman-update.yml', subtext: 'Rolling rootless container pull and systemd daemon reload', action: onOpenPlaybook },
  ].filter(p => !query.trim() || p.title.toLowerCase().includes(query.toLowerCase()) || p.subtext.toLowerCase().includes(query.toLowerCase()));

  const actions = [
    { title: 'Open Floating Ghostty Terminal', action: onOpenTerminal, icon: 'terminal', desc: 'PTY WebSocket session' },
    { title: 'Run Playbook Runner', action: onOpenPlaybook, icon: 'play_arrow', desc: 'Ansible execution with dry-run' },
    ...(onOpenPlaybookEditor
      ? [{ title: 'Manage & Edit Ansible Playbooks', action: onOpenPlaybookEditor, icon: 'menu_book', desc: 'Add, edit, or delete cluster playbooks' }]
      : []),
    { title: 'Inspect Tailscale Peer Mesh', action: onOpenTerminal, icon: 'hub', desc: '48 nodes telemetry' },
  ].filter(a => !query.trim() || a.title.toLowerCase().includes(query.toLowerCase()) || a.desc.toLowerCase().includes(query.toLowerCase()));

  return (
    <div className="max-h-80 overflow-y-auto p-2 font-mono text-xs space-y-2">
      {/* Global hits from GET /api/search, grouped by kind */}
      {remoteGroups.length > 0 && (
        <div>
          <div className="text-[10px] text-[#8d909b] uppercase px-2 py-1 font-bold">
            Global results ({remoteResults.length})
          </div>
          {remoteGroups.map(group => (
            <div key={group.kind}>
              <div className="text-[10px] text-[#8d909b] px-2 py-1">{group.label}</div>
              {group.items.map((result, index) => {
                const action = globalResultAction(result, nodes);
                const body = (
                  <>
                    <div className="flex items-center gap-2 min-w-0">
                      <span className="material-symbols-outlined text-[16px] text-[#b0c9ff]">
                        {RESULT_ICONS[result.kind]}
                      </span>
                      <div className="min-w-0">
                        <span className="font-bold text-[#dfe1fa] block truncate">{result.title}</span>
                        <p className="text-[10px] text-[#8d909b] truncate">{result.subtitle || result.hostName}</p>
                      </div>
                    </div>
                    {action && (
                      <span className="text-[#8cd6cb] text-[10px] shrink-0">
                        {action.node.tailscaleIp || action.node.name}
                      </span>
                    )}
                  </>
                );
                return action ? (
                  <button
                    key={`${group.kind}-${index}`}
                    type="button"
                    onClick={() => {
                      onSelectNode(action.node, action.targetTab);
                      onClose();
                    }}
                    className="w-full text-left p-2 rounded hover:bg-[#1b1e31] flex items-center justify-between transition-colors cursor-pointer group"
                  >
                    {body}
                  </button>
                ) : (
                  <div
                    key={`${group.kind}-${index}`}
                    aria-disabled="true"
                    title="Host is not loaded in this view"
                    className="w-full p-2 rounded flex items-center justify-between opacity-60"
                  >
                    {body}
                  </div>
                );
              })}
            </div>
          ))}
        </div>
      )}

      {/* Work items from the loaded task list, matched locally as the user types */}
      {taskHits.length > 0 && (
        <div>
          <div className="text-[10px] text-[#8d909b] uppercase px-2 py-1 font-bold">
            Work items ({taskHits.length})
          </div>
          {taskHits.map(task => {
            const meta = TASK_STATUS_META[task.status];
            const body = (
              <>
                <span className={`material-symbols-outlined text-[16px] ${meta.color}`}>{meta.icon}</span>
                <div className="min-w-0">
                  <span className="font-bold text-[#dfe1fa] block truncate">{task.description}</span>
                  <p className="text-[10px] text-[#8d909b] truncate">
                    {task.category} · {task.nodeTarget} · {task.status}
                  </p>
                </div>
              </>
            );
            return onOpenTask ? (
              <button
                key={task.id}
                type="button"
                onClick={() => {
                  onOpenTask(task);
                  onClose();
                }}
                className="w-full text-left p-2 rounded hover:bg-[#1b1e31] flex items-center gap-2 transition-colors cursor-pointer group"
              >
                {body}
              </button>
            ) : (
              <div
                key={task.id}
                aria-disabled="true"
                title="Task details are not available here"
                className="w-full p-2 rounded flex items-center gap-2 opacity-60"
              >
                {body}
              </div>
            );
          })}
        </div>
      )}

      {/* Nodes */}
      <div>
        <div className="text-[10px] text-[#8d909b] uppercase px-2 py-1 font-bold">
          Hosts &amp; Nodes ({filteredNodes.length})
        </div>
        {filteredNodes.length > 0 ? (
          filteredNodes.map(node => (
            <button
              key={node.id}
              type="button"
              onClick={() => {
                onSelectNode(node);
                onClose();
              }}
              className="w-full text-left p-2 rounded hover:bg-[#1b1e31] flex items-center justify-between transition-colors cursor-pointer group"
            >
              <div className="flex items-center gap-2">
                <span className="w-2 h-2 rounded-full bg-[#8cd6cb] animate-pulse"></span>
                <span className="font-bold text-[#dfe1fa] group-hover:text-[#b0c9ff]">{node.name}</span>
                <span className="text-[#8d909b] text-[10px]">{node.osDescription}</span>
              </div>
              <span className="text-[#8cd6cb] text-[10px]">{node.tailscaleIp}</span>
            </button>
          ))
        ) : (
          <div className="text-[#8d909b] px-2 py-1 text-[11px]">No matching nodes found.</div>
        )}
      </div>

      {/* Playbooks */}
      {playbooks.length > 0 && (
        <div>
          <div className="text-[10px] text-[#8d909b] uppercase px-2 py-1 font-bold">
            Ansible Playbooks ({playbooks.length})
          </div>
          {playbooks.map(p => (
            <button
              key={p.title}
              type="button"
              onClick={() => {
                p.action();
                onClose();
              }}
              className="w-full text-left p-2 rounded hover:bg-[#1b1e31] flex items-center justify-between transition-colors cursor-pointer group"
            >
              <div className="flex items-center gap-2">
                <span className="material-symbols-outlined text-[16px] text-[#b0c9ff]">play_arrow</span>
                <div>
                  <span className="font-bold text-[#dfe1fa] group-hover:text-[#b0c9ff]">{p.title}</span>
                  <p className="text-[10px] text-[#8d909b]">{p.subtext}</p>
                </div>
              </div>
            </button>
          ))}
        </div>
      )}

      {/* Quick Actions */}
      {actions.length > 0 && (
        <div>
          <div className="text-[10px] text-[#8d909b] uppercase px-2 py-1 font-bold">
            Quick Orchestration Actions
          </div>
          {actions.map((act, i) => (
            <button
              key={i}
              type="button"
              onClick={() => {
                act.action();
                onClose();
              }}
              className="w-full text-left p-2 rounded hover:bg-[#1b1e31] flex items-center justify-between text-[#c3c6d2] hover:text-[#dfe1fa] cursor-pointer"
            >
              <div className="flex items-center gap-2">
                <span className="material-symbols-outlined text-[16px] text-[#8cd6cb]">{act.icon}</span>
                <span>{act.title}</span>
              </div>
              <span className="text-[10px] text-[#8d909b]">{act.desc}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
};
