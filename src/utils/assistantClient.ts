/**
 * Client for the ATC read-only assistant API.
 *
 * Wire contract (backend-go/pkg/assistant):
 *   GET  /api/assistant/config  -> AssistantProviderConfig (secrets masked)
 *   PUT  /api/assistant/config  -> AssistantProviderConfig
 *   GET  /api/assistant/tools   -> { tools, count, readOnly }
 *   POST /api/assistant/chat    -> text/event-stream of AssistantStreamEvent
 *   POST /api/assistant/test    -> { success, provider, model, reply }
 */

export interface AssistantProviderInfo {
  id: string;
  label: string;
  defaultModel: string;
  defaultUrl: string;
  requiresKey: boolean;
}

export interface AssistantProviderConfig {
  provider: string;
  model: string;
  baseUrl: string;
  apiKeyVaultSecretId: string;
  maxTokens: number;
  temperature: number;
  systemPrompt: string;
  providers: AssistantProviderInfo[];
  apiKeyConfigured: boolean;
  apiKeySource: string;
  apiKeyHint: string;
  apiKeyMasked: string;
}

/** The writable subset sent back to the daemon. */
export type AssistantProviderInput = Pick<
  AssistantProviderConfig,
  'provider' | 'model' | 'baseUrl' | 'apiKeyVaultSecretId' | 'maxTokens' | 'temperature' | 'systemPrompt'
>;

export interface AssistantToolTrace {
  id: string;
  name: string;
  arguments?: unknown;
  result?: unknown;
  ok?: boolean;
  error?: string;
}

export interface AssistantChatMessage {
  id: string;
  role: 'user' | 'assistant';
  content: string;
  toolCalls?: AssistantToolTrace[];
  error?: string;
}

export type AssistantStreamEvent =
  | { type: 'delta'; text: string }
  | { type: 'tool_call'; toolCallId: string; toolName: string; arguments?: unknown }
  | {
      type: 'tool_result';
      toolCallId: string;
      toolName: string;
      ok?: boolean;
      result?: unknown;
      error?: string;
    }
  | { type: 'error'; error: string }
  | { type: 'done' };

export interface AssistantToolSpec {
  name: string;
  description: string;
  parameters: unknown;
}

export interface AssistantToolsResponse {
  tools: AssistantToolSpec[];
  count: number;
  readOnly: boolean;
}

const CHAT_ENDPOINT = '/api/assistant/chat';
const CONFIG_ENDPOINT = '/api/assistant/config';
const TOOLS_ENDPOINT = '/api/assistant/tools';
const TEST_ENDPOINT = '/api/assistant/test';

/**
 * Parses complete SSE blocks out of a streaming buffer. Returns the parsed
 * events plus the unterminated tail that must be kept for the next chunk.
 * Malformed data lines (keep-alives, partial JSON) are skipped, never thrown.
 */
export function parseSSEBuffer(buffer: string): { events: AssistantStreamEvent[]; rest: string } {
  const blocks = buffer.split('\n\n');
  const rest = blocks.pop() ?? '';
  const events: AssistantStreamEvent[] = [];
  for (const block of blocks) {
    const data = block
      .split('\n')
      .filter(line => line.startsWith('data:'))
      .map(line => line.slice(5).trimStart())
      .join('\n')
      .trim();
    if (!data) continue;
    try {
      const parsed = JSON.parse(data) as AssistantStreamEvent;
      if (parsed && typeof parsed === 'object' && typeof (parsed as any).type === 'string') {
        events.push(parsed);
      }
    } catch {
      // A provider/agent keep-alive or a truncated frame: ignore it and wait
      // for the next complete block.
    }
  }
  return { events, rest };
}

/** Maps UI history to the daemon's request shape (only user/assistant turns). */
export function buildChatHistory(
  messages: AssistantChatMessage[]
): Array<{ role: 'user' | 'assistant'; content: string }> {
  const out: Array<{ role: 'user' | 'assistant'; content: string }> = [];
  for (const m of messages) {
    const content = m.content.trim();
    if (!content) continue;
    out.push({ role: m.role, content });
    if (out.length >= 100) break;
  }
  return out;
}

/**
 * Applies one stream event to the assistant message being built. Pure so the
 * streaming reducer is testable without a browser.
 */
export function applyAssistantEvent(
  message: AssistantChatMessage,
  event: AssistantStreamEvent
): AssistantChatMessage {
  switch (event.type) {
    case 'delta':
      return { ...message, content: message.content + event.text };
    case 'tool_call': {
      const traces = message.toolCalls ? [...message.toolCalls] : [];
      traces.push({
        id: event.toolCallId,
        name: event.toolName,
        arguments: event.arguments,
      });
      return { ...message, toolCalls: traces };
    }
    case 'tool_result': {
      const traces = message.toolCalls ? [...message.toolCalls] : [];
      const idx = traces.findIndex(t => t.id === event.toolCallId);
      const next: AssistantToolTrace = {
        id: event.toolCallId,
        name: event.toolName,
        result: event.result,
        ok: event.ok,
        error: event.error,
      };
      if (idx >= 0) traces[idx] = { ...traces[idx], ...next };
      else traces.push(next);
      return { ...message, toolCalls: traces };
    }
    case 'error':
      return { ...message, error: event.error };
    case 'done':
    default:
      return message;
  }
}

async function readError(res: Response): Promise<string> {
  const text = await res.text().catch(() => '');
  try {
    const parsed = JSON.parse(text);
    if (parsed && typeof parsed.error === 'string') return parsed.error;
  } catch {
    // not JSON
  }
  return text || `Assistant request failed (HTTP ${res.status})`;
}

export interface StreamChatOptions {
  onEvent: (event: AssistantStreamEvent) => void;
  signal?: AbortSignal;
  fetchImpl?: typeof fetch;
}

/**
 * POSTs the conversation and consumes the SSE stream, invoking onEvent for
 * every parsed event. Throws a real error when the daemon or provider fails
 * before the stream starts.
 */
export async function streamAssistantChat(
  messages: AssistantChatMessage[],
  options: StreamChatOptions
): Promise<void> {
  const fetchImpl = options.fetchImpl ?? fetch;
  const history = buildChatHistory(messages);
  if (history.length === 0) throw new Error('Nothing to send');
  const res = await fetchImpl(CHAT_ENDPOINT, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ messages: history }),
    signal: options.signal,
  });
  if (!res.ok) {
    throw new Error(await readError(res));
  }
  if (!res.body) {
    throw new Error('Streaming is not supported by this browser');
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    const parsed = parseSSEBuffer(buffer);
    buffer = parsed.rest;
    for (const event of parsed.events) options.onEvent(event);
  }
  buffer += decoder.decode();
  if (buffer.trim()) {
    const parsed = parseSSEBuffer(buffer + '\n\n');
    for (const event of parsed.events) options.onEvent(event);
  }
}

/** Fetches the credential-safe provider configuration. */
export async function fetchAssistantConfig(
  fetchImpl: typeof fetch = fetch
): Promise<AssistantProviderConfig> {
  const res = await fetchImpl(CONFIG_ENDPOINT);
  if (!res.ok) throw new Error(await readError(res));
  return (await res.json()) as AssistantProviderConfig;
}

/** Persists provider configuration and returns the re-read masked view. */
export async function saveAssistantConfig(
  config: AssistantProviderInput,
  fetchImpl: typeof fetch = fetch
): Promise<AssistantProviderConfig> {
  const res = await fetchImpl(CONFIG_ENDPOINT, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(config),
  });
  if (!res.ok) throw new Error(await readError(res));
  return (await res.json()) as AssistantProviderConfig;
}

/** Lists the closed read-only tool registry. */
export async function fetchAssistantTools(
  fetchImpl: typeof fetch = fetch
): Promise<AssistantToolsResponse> {
  const res = await fetchImpl(TOOLS_ENDPOINT);
  if (!res.ok) throw new Error(await readError(res));
  return (await res.json()) as AssistantToolsResponse;
}

/** Runs one real provider round-trip to check connectivity. */
export async function testAssistantProvider(
  fetchImpl: typeof fetch = fetch
): Promise<{ success: boolean; provider: string; model: string; reply: string }> {
  const res = await fetchImpl(TEST_ENDPOINT, { method: 'POST' });
  if (!res.ok) throw new Error(await readError(res));
  return (await res.json()) as { success: boolean; provider: string; model: string; reply: string };
}

// ---------------------------------------------------------------------------
// Client-side conversation history (v1 keeps it in the browser)
// ---------------------------------------------------------------------------

export const ASSISTANT_HISTORY_KEY = 'atc.assistant.history.v1';
export const ASSISTANT_HISTORY_LIMIT = 60;

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

function defaultStorage(): StorageLike | null {
  try {
    return typeof window !== 'undefined' ? window.localStorage : null;
  } catch {
    return null;
  }
}

/** Loads saved history, dropping anything that is not a well-formed message. */
export function loadAssistantHistory(storage: StorageLike | null = defaultStorage()): AssistantChatMessage[] {
  if (!storage) return [];
  try {
    const raw = storage.getItem(ASSISTANT_HISTORY_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(
      (m): m is AssistantChatMessage =>
        m && typeof m === 'object' && typeof m.id === 'string' &&
        (m.role === 'user' || m.role === 'assistant') && typeof m.content === 'string'
    );
  } catch {
    return [];
  }
}

/** Persists history, capped so localStorage cannot grow without bound. */
export function saveAssistantHistory(
  messages: AssistantChatMessage[],
  storage: StorageLike | null = defaultStorage()
): void {
  if (!storage) return;
  try {
    const capped = messages.slice(-ASSISTANT_HISTORY_LIMIT);
    storage.setItem(ASSISTANT_HISTORY_KEY, JSON.stringify(capped));
  } catch {
    // Quota or private mode: history simply is not persisted.
  }
}

/** Clears persisted history. */
export function clearAssistantHistory(storage: StorageLike | null = defaultStorage()): void {
  if (!storage) return;
  try {
    storage.removeItem(ASSISTANT_HISTORY_KEY);
  } catch {
    // ignore
  }
}
