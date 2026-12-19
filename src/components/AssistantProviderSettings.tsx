import React, { useCallback, useEffect, useState } from 'react';
import {
  fetchAssistantConfig,
  saveAssistantConfig,
  testAssistantProvider,
  type AssistantProviderConfig,
  type AssistantProviderInput,
} from '../utils/assistantClient.ts';

export interface AssistantProviderFormProps {
  config: AssistantProviderConfig;
  onChange: (patch: Partial<AssistantProviderConfig>) => void;
  onSave: () => void;
  onTest: () => void;
  saving?: boolean;
  testing?: boolean;
  feedback?: { type: 'success' | 'error'; message: string } | null;
}

const inputClass =
  'w-full bg-[#0f1224] border border-[#26293c] rounded px-2 py-1.5 font-mono text-xs text-[#dfe1fa] placeholder:text-[#5b5e6b] focus:outline-none focus:border-[#8cd6cb]/50';
const labelClass = 'font-mono text-[10px] uppercase tracking-wider text-[#8d909b]';
const fieldClass = 'flex flex-col gap-1';

/** Pure form for provider configuration; exported for rendering tests. */
export const AssistantProviderForm: React.FC<AssistantProviderFormProps> = ({
  config,
  onChange,
  onSave,
  onTest,
  saving = false,
  testing = false,
  feedback = null,
}) => {
  const active = config.providers.find(p => p.id === config.provider);
  return (
    <div className="flex flex-col gap-3" data-testid="assistant-provider-form">
      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
        <div className={fieldClass}>
          <label className={labelClass} htmlFor="assistant-provider">
            Provider
          </label>
          <select
            id="assistant-provider"
            className={inputClass}
            value={config.provider}
            onChange={event => onChange({ provider: event.target.value })}
          >
            {config.providers.map(p => (
              <option key={p.id} value={p.id}>
                {p.label}
              </option>
            ))}
          </select>
          <span className="font-mono text-[10px] text-[#5b5e6b]">
            {active?.requiresKey ? 'Requires an API key (environment or vault).' : 'No API key needed for a local server.'}
          </span>
        </div>

        <div className={fieldClass}>
          <label className={labelClass} htmlFor="assistant-model">
            Model
          </label>
          <input
            id="assistant-model"
            className={inputClass}
            value={config.model}
            placeholder={active?.defaultModel}
            onChange={event => onChange({ model: event.target.value })}
          />
        </div>

        <div className={fieldClass}>
          <label className={labelClass} htmlFor="assistant-base-url">
            Base URL
          </label>
          <input
            id="assistant-base-url"
            className={inputClass}
            value={config.baseUrl}
            placeholder={active?.defaultUrl}
            onChange={event => onChange({ baseUrl: event.target.value })}
          />
          <span className="font-mono text-[10px] text-[#5b5e6b]">
            OpenAI-compatible endpoints must include the /v1 suffix.
          </span>
        </div>

        <div className={fieldClass}>
          <label className={labelClass} htmlFor="assistant-vault-ref">
            API Key Vault Variable
          </label>
          <input
            id="assistant-vault-ref"
            className={inputClass}
            value={config.apiKeyVaultSecretId}
            placeholder="e.g. assistant_api_key"
            onChange={event => onChange({ apiKeyVaultSecretId: event.target.value })}
          />
          <span className="font-mono text-[10px] text-[#8d909b]" data-testid="assistant-key-status">
            {config.apiKeyMasked
              ? `Key: ${config.apiKeyMasked}`
              : 'Key: not configured (set an env var or reference a vault variable)'}
          </span>
        </div>

        <div className={fieldClass}>
          <label className={labelClass} htmlFor="assistant-max-tokens">
            Max Tokens
          </label>
          <input
            id="assistant-max-tokens"
            type="number"
            min={64}
            max={32768}
            className={inputClass}
            value={config.maxTokens}
            onChange={event => onChange({ maxTokens: Number(event.target.value) })}
          />
        </div>

        <div className={fieldClass}>
          <label className={labelClass} htmlFor="assistant-temperature">
            Temperature
          </label>
          <input
            id="assistant-temperature"
            type="number"
            step="0.1"
            min={0}
            max={2}
            className={inputClass}
            value={config.temperature}
            onChange={event => onChange({ temperature: Number(event.target.value) })}
          />
        </div>
      </div>

      <div className={fieldClass}>
        <label className={labelClass} htmlFor="assistant-system-prompt">
          Extra System Instructions (optional)
        </label>
        <textarea
          id="assistant-system-prompt"
          rows={3}
          className={inputClass}
          value={config.systemPrompt}
          placeholder="e.g. Prefer short answers and always name the host."
          onChange={event => onChange({ systemPrompt: event.target.value })}
        />
      </div>

      {feedback && (
        <div
          role={feedback.type === 'error' ? 'alert' : 'status'}
          className={`px-3 py-2 rounded border font-mono text-[11px] ${
            feedback.type === 'error'
              ? 'bg-[#331114] text-[#ffb4ab] border-[#ffb4ab]/30'
              : 'bg-[#0f231e] text-[#8cd6cb] border-[#8cd6cb]/30'
          }`}
        >
          {feedback.message}
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          onClick={onSave}
          disabled={saving}
          className="px-3 py-1.5 rounded bg-[#b0c9ff] text-[#002e68] font-mono text-xs font-bold disabled:opacity-40 cursor-pointer"
        >
          {saving ? 'Saving…' : 'Save provider settings'}
        </button>
        <button
          type="button"
          onClick={onTest}
          disabled={testing}
          className="px-3 py-1.5 rounded bg-[#26293c] text-[#dfe1fa] border border-[#434750]/50 font-mono text-xs disabled:opacity-40 cursor-pointer"
        >
          {testing ? 'Testing…' : 'Test connection'}
        </button>
      </div>
    </div>
  );
};

const toInput = (config: AssistantProviderConfig): AssistantProviderInput => ({
  provider: config.provider,
  model: config.model,
  baseUrl: config.baseUrl,
  apiKeyVaultSecretId: config.apiKeyVaultSecretId,
  maxTokens: config.maxTokens,
  temperature: config.temperature,
  systemPrompt: config.systemPrompt,
});

/**
 * Datacenter settings page for the assistant's model provider.
 *
 * Reads/writes GET/PUT /api/assistant/config. The API key itself is never
 * entered or returned here: only the name of the Ansible Vault variable (or an
 * environment variable, reported masked) that holds it.
 */
export const AssistantProviderSettings: React.FC = () => {
  const [config, setConfig] = useState<AssistantProviderConfig | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [feedback, setFeedback] = useState<{ type: 'success' | 'error'; message: string } | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      setConfig(await fetchAssistantConfig());
    } catch (err: any) {
      setError(err?.message || 'Failed to load assistant configuration');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const handleChange = useCallback((patch: Partial<AssistantProviderConfig>) => {
    setConfig(prev => {
      if (!prev) return prev;
      const next = { ...prev, ...patch };
      if (patch.provider && patch.provider !== prev.provider) {
        const meta = prev.providers.find(p => p.id === patch.provider);
        if (meta) {
          next.model = meta.defaultModel;
          next.baseUrl = meta.defaultUrl;
        }
      }
      return next;
    });
    setFeedback(null);
  }, []);

  const handleSave = useCallback(async () => {
    if (!config) return;
    setSaving(true);
    setFeedback(null);
    try {
      const updated = await saveAssistantConfig(toInput(config));
      setConfig(updated);
      setFeedback({ type: 'success', message: 'Provider settings saved.' });
    } catch (err: any) {
      setFeedback({ type: 'error', message: err?.message || 'Failed to save provider settings' });
    } finally {
      setSaving(false);
    }
  }, [config]);

  const handleTest = useCallback(async () => {
    setTesting(true);
    setFeedback(null);
    try {
      const result = await testAssistantProvider();
      setFeedback({
        type: 'success',
        message: `Connected to ${result.provider} (${result.model})${result.reply ? `: ${result.reply}` : ''}`,
      });
    } catch (err: any) {
      setFeedback({ type: 'error', message: err?.message || 'Provider connection test failed' });
    } finally {
      setTesting(false);
    }
  }, []);

  if (loading) {
    return (
      <div className="p-3 rounded-lg bg-[#171a2d] border border-[#26293c] text-xs font-mono text-[#8d909b]">
        Loading assistant provider settings…
      </div>
    );
  }

  if (error) {
    return (
      <div
        role="alert"
        className="p-3 rounded-lg bg-[#311c1c] border border-[#ffb4ab]/30 text-xs font-mono text-[#ffb4ab] flex flex-wrap items-center justify-between gap-2"
      >
        <span>{error}</span>
        <button
          type="button"
          onClick={load}
          className="px-2 py-1 rounded text-[11px] font-mono font-bold text-white bg-[#1f6feb] hover:bg-[#388bfd] cursor-pointer"
        >
          Retry
        </button>
      </div>
    );
  }

  if (!config) {
    return (
      <div className="p-3 rounded-lg bg-[#311c1c] border border-[#ffb4ab]/30 text-xs font-mono text-[#ffb4ab]">
        The daemon returned no assistant configuration.
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="rounded-lg bg-[#121528] border border-[#26293c] p-4 shadow-md flex flex-col gap-3">
        <div className="flex items-center gap-2">
          <span className="material-symbols-outlined text-[#b0c9ff] text-[20px]">smart_toy</span>
          <div>
            <h2 className="font-mono text-sm font-bold text-[#dfe1fa]">Model Provider</h2>
            <p className="font-mono text-[10px] text-[#8d909b]">
              The assistant proxies to this provider. Keys come from the environment or an Ansible Vault variable and are never displayed.
            </p>
          </div>
        </div>
        <AssistantProviderForm
          config={config}
          onChange={handleChange}
          onSave={() => void handleSave()}
          onTest={() => void handleTest()}
          saving={saving}
          testing={testing}
          feedback={feedback}
        />
      </div>

      <div className="rounded-lg bg-[#171a2d] border border-[#26293c] p-4 font-mono text-[11px] text-[#8d909b] flex flex-col gap-1">
        <span className="text-[#dfe1fa] font-bold uppercase tracking-wider text-[10px]">Safety boundary</span>
        <span>The assistant can only call ATC&apos;s read-only tool registry. It has no shell, no Ansible and no arbitrary HTTP access, and the daemon enforces that server-side.</span>
      </div>
    </div>
  );
};

export default AssistantProviderSettings;
