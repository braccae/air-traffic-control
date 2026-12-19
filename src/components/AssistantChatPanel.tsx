import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  applyAssistantEvent,
  clearAssistantHistory,
  fetchAssistantConfig,
  loadAssistantHistory,
  saveAssistantHistory,
  streamAssistantChat,
  type AssistantChatMessage,
  type AssistantProviderConfig,
} from '../utils/assistantClient.ts';

let messageCounter = 0;

/** Stable id generator for optimistic chat messages. */
export function newAssistantMessageId(prefix: string): string {
  messageCounter += 1;
  return `${prefix}-${Date.now()}-${messageCounter}`;
}

export interface AssistantChatPanelProps {
  open: boolean;
  onClose: () => void;
  fetchImpl?: typeof fetch;
}

const SUGGESTIONS = [
  'Which hosts are in the inventory?',
  'What containers run on the first host?',
  'Show the most recent tasks and their status.',
];

const ToolTraceChip: React.FC<{ trace: NonNullable<AssistantChatMessage['toolCalls']>[number] }> = ({ trace }) => {
  const failed = trace.ok === false || Boolean(trace.error);
  return (
    <span
      className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border font-mono text-[10px] ${
        failed
          ? 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30'
          : 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30'
      }`}
      title={trace.error || (trace.result !== undefined ? JSON.stringify(trace.result).slice(0, 400) : trace.name)}
    >
      <span className="material-symbols-outlined text-[12px]">
        {failed ? 'error' : 'database'}
      </span>
      {trace.name}
    </span>
  );
};

/** One conversation bubble; exported for rendering tests. */
export const AssistantMessageBubble: React.FC<{ message: AssistantChatMessage }> = ({ message }) => {
  const isUser = message.role === 'user';
  return (
    <div className={`flex flex-col gap-1 ${isUser ? 'items-end' : 'items-start'}`}>
      <span className="font-mono text-[9px] uppercase tracking-wider text-[#8d909b]">
        {isUser ? 'Operator' : 'ATC Assistant'}
      </span>
      <div
        className={`max-w-[95%] rounded-lg px-3 py-2 text-xs font-mono whitespace-pre-wrap break-words border ${
          isUser
            ? 'bg-[#1b2a38] text-[#dfe1fa] border-[#8cd6cb]/25'
            : 'bg-[#171a2d] text-[#dfe1fa] border-[#26293c]'
        }`}
        data-testid={`assistant-message-${message.role}`}
      >
        {message.content || (message.role === 'assistant' ? '…' : '')}
        {message.toolCalls && message.toolCalls.length > 0 && (
          <div className="flex flex-wrap gap-1 mt-2">
            {message.toolCalls.map(trace => (
              <ToolTraceChip key={trace.id} trace={trace} />
            ))}
          </div>
        )}
        {message.error && (
          <div className="mt-2 text-[11px] text-[#ffb4ab] border-t border-[#ffb4ab]/20 pt-1">
            {message.error}
          </div>
        )}
      </div>
    </div>
  );
};

/**
 * Right-hand chat drawer for the read-only ATC assistant.
 *
 * History is client-side (localStorage) for v1. The daemon owns the tool
 * registry and the provider proxy; this component only renders stream events.
 */
export const AssistantChatPanel: React.FC<AssistantChatPanelProps> = ({ open, onClose, fetchImpl }) => {
  const [messages, setMessages] = useState<AssistantChatMessage[]>(() => loadAssistantHistory());
  const [input, setInput] = useState('');
  const [streaming, setStreaming] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [config, setConfig] = useState<AssistantProviderConfig | null>(null);
  const [configError, setConfigError] = useState<string | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const scrollRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    // Persist only settled turns: writing localStorage on every streamed
    // token would be wasteful.
    if (!streaming) saveAssistantHistory(messages);
  }, [messages, streaming]);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setConfigError(null);
    fetchAssistantConfig(fetchImpl)
      .then(next => {
        if (!cancelled) setConfig(next);
      })
      .catch((err: unknown) => {
        if (!cancelled) setConfigError(err instanceof Error ? err.message : 'Failed to load assistant configuration');
      });
    return () => {
      cancelled = true;
    };
  }, [open, fetchImpl]);

  useEffect(() => {
    if (scrollRef.current) {
      scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
    }
  }, [messages, open]);

  const handleSend = useCallback(async () => {
    const text = input.trim();
    if (!text || streaming) return;
    setError(null);
    const userMessage: AssistantChatMessage = { id: newAssistantMessageId('user'), role: 'user', content: text };
    const assistantMessage: AssistantChatMessage = { id: newAssistantMessageId('assistant'), role: 'assistant', content: '' };
    const history = [...messages, userMessage];
    setMessages([...history, assistantMessage]);
    setInput('');
    setStreaming(true);
    const controller = new AbortController();
    abortRef.current = controller;
    try {
      await streamAssistantChat(history, {
        fetchImpl,
        signal: controller.signal,
        onEvent: event => {
          setMessages(prev =>
            prev.map(m => (m.id === assistantMessage.id ? applyAssistantEvent(m, event) : m))
          );
        },
      });
    } catch (err: any) {
      const message = err?.message || 'Assistant request failed';
      if (err?.name === 'AbortError') {
        setMessages(prev =>
          prev.map(m =>
            m.id === assistantMessage.id
              ? { ...m, content: `${m.content}${m.content ? '\n\n' : ''}(stopped)` }
              : m
          )
        );
      } else {
        setError(message);
        setMessages(prev =>
          prev.map(m => (m.id === assistantMessage.id ? { ...m, error: message } : m))
        );
      }
    } finally {
      setStreaming(false);
      abortRef.current = null;
    }
  }, [input, streaming, messages, fetchImpl]);

  const handleStop = useCallback(() => {
    abortRef.current?.abort();
  }, []);

  const handleClear = useCallback(() => {
    setMessages([]);
    setError(null);
    clearAssistantHistory();
  }, []);

  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
      if (event.key === 'Enter' && !event.shiftKey) {
        event.preventDefault();
        void handleSend();
      }
    },
    [handleSend]
  );

  if (!open) return null;

  const providerMeta = config?.providers.find(p => p.id === config.provider);
  const needsKey = providerMeta ? providerMeta.requiresKey : true;
  const keyWarning = config && needsKey && !config.apiKeyConfigured;

  return (
    <aside
      className="fixed right-3 top-12 bottom-[calc(var(--console-height,176px)+0.75rem)] z-40 w-[430px] max-w-[calc(100vw-1.5rem)] flex flex-col rounded-lg border border-[#26293c] bg-[#121528] shadow-2xl overflow-hidden"
      data-testid="assistant-chat-panel"
      aria-label="ATC Assistant chat panel"
    >
      <header className="flex items-center justify-between gap-2 px-3 py-2 border-b border-[#26293c] bg-[#171a2d]">
        <div className="flex items-center gap-2 min-w-0">
          <span className="material-symbols-outlined text-[#b0c9ff] text-[20px]">smart_toy</span>
          <div className="min-w-0">
            <h2 className="font-mono text-xs font-bold text-[#dfe1fa] leading-tight">ATC Assistant</h2>
            <span className="font-mono text-[10px] text-[#8d909b] truncate block">
              {config ? `${config.provider} · ${config.model}` : 'read-only homelab copilot'}
            </span>
          </div>
        </div>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={handleClear}
            className="px-1.5 py-1 rounded text-[#8d909b] hover:text-[#dfe1fa] hover:bg-[#26293c] cursor-pointer"
            title="Clear conversation"
            aria-label="Clear conversation"
          >
            <span className="material-symbols-outlined text-[16px]">delete_sweep</span>
          </button>
          <button
            type="button"
            onClick={onClose}
            className="px-1.5 py-1 rounded text-[#8d909b] hover:text-[#dfe1fa] hover:bg-[#26293c] cursor-pointer"
            title="Close assistant"
            aria-label="Close assistant"
          >
            <span className="material-symbols-outlined text-[16px]">close</span>
          </button>
        </div>
      </header>

      {(configError || keyWarning || error) && (
        <div className="px-3 py-2 border-b border-[#26293c] flex flex-col gap-1">
          {configError && (
            <span className="text-[10px] font-mono text-[#ffb4ab]" role="alert">
              {configError}
            </span>
          )}
          {keyWarning && (
            <span className="text-[10px] font-mono text-[#f9c068]" role="status">
              No API key for {config?.provider}. Configure one under Datacenter → Settings → AI Assistant → Model Provider.
            </span>
          )}
          {error && (
            <span className="text-[10px] font-mono text-[#ffb4ab]" role="alert">
              {error}
            </span>
          )}
        </div>
      )}

      <div ref={scrollRef} className="flex-1 overflow-y-auto px-3 py-3 flex flex-col gap-3 scrollbar-thin">
        {messages.length === 0 ? (
          <div className="flex flex-col gap-2 mt-2">
            <div className="flex items-center gap-2 text-[#8d909b]">
              <span className="material-symbols-outlined text-[18px] text-[#8cd6cb]">shield</span>
              <span className="font-mono text-[11px]">
                Read-only: I can inspect ATC state but never change a host.
              </span>
            </div>
            {SUGGESTIONS.map(s => (
              <button
                key={s}
                type="button"
                onClick={() => setInput(s)}
                className="text-left px-2.5 py-1.5 rounded border border-[#26293c] bg-[#171a2d] hover:bg-[#1b1e31] text-[11px] font-mono text-[#c3c6d2] cursor-pointer"
              >
                {s}
              </button>
            ))}
          </div>
        ) : (
          messages.map(message => <AssistantMessageBubble key={message.id} message={message} />)
        )}
      </div>

      <footer className="border-t border-[#26293c] bg-[#171a2d] p-2">
        <div className="flex items-end gap-2">
          <textarea
            value={input}
            onChange={event => setInput(event.target.value)}
            onKeyDown={handleKeyDown}
            rows={2}
            placeholder="Ask about hosts, containers, VMs, services… (Enter to send, Shift+Enter for newline)"
            aria-label="Assistant message"
            className="flex-1 resize-none bg-[#0f1224] border border-[#26293c] rounded px-2 py-1.5 font-mono text-xs text-[#dfe1fa] placeholder:text-[#5b5e6b] focus:outline-none focus:border-[#8cd6cb]/50"
          />
          {streaming ? (
            <button
              type="button"
              onClick={handleStop}
              className="px-2.5 py-2 rounded bg-[#331114] text-[#ffb4ab] border border-[#ffb4ab]/30 font-mono text-xs font-bold cursor-pointer"
              aria-label="Stop response"
            >
              <span className="material-symbols-outlined text-[16px]">stop_circle</span>
            </button>
          ) : (
            <button
              type="button"
              onClick={() => void handleSend()}
              disabled={!input.trim()}
              className="px-2.5 py-2 rounded bg-[#b0c9ff] text-[#002e68] font-mono text-xs font-bold disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
              aria-label="Send message"
            >
              <span className="material-symbols-outlined text-[16px]">send</span>
            </button>
          )}
        </div>
        <p className="mt-1 font-mono text-[9px] text-[#5b5e6b]">
          Read-only tools only · history kept in this browser
        </p>
      </footer>
    </aside>
  );
};

export default AssistantChatPanel;
