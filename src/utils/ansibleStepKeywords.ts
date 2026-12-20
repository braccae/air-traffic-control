import type { AnsibleTaskStep } from '../types/index.ts';

/**
 * Ansible task keywords that must never be forwarded as module arguments.
 * Plugin compilers used to embed them in a step's `parameters`; both the TS
 * fallback compiler and the daemon-backed driver hoist them to task level so
 * old and new payloads compile to valid playbooks.
 */
const STEP_KEYWORDS = new Set(['become', 'become_user', 'become_method']);

export type StepBecomeFields = Pick<AnsibleTaskStep, 'become' | 'becomeUser' | 'becomeMethod'>;

type StepLike = Partial<AnsibleTaskStep> & {
  parameters?: Record<string, any>;
  params?: Record<string, any>;
};

/**
 * Splits become keywords out of a step's module parameters.
 * Explicit task-level fields win over legacy values still inside parameters.
 */
export function splitStepBecome(step: StepLike): {
  fields: StepBecomeFields;
  parameters: Record<string, any>;
} {
  const source = step.parameters || step.params || {};
  const parameters: Record<string, any> = {};
  let legacyBecome: boolean | undefined;
  let legacyUser: string | undefined;
  let legacyMethod: string | undefined;

  for (const [key, value] of Object.entries(source)) {
    if (!STEP_KEYWORDS.has(key)) {
      parameters[key] = value;
      continue;
    }
    if (key === 'become' && typeof value === 'boolean') legacyBecome = value;
    if (key === 'become_user' && typeof value === 'string') legacyUser = value;
    if (key === 'become_method' && typeof value === 'string') legacyMethod = value;
  }

  const become = step.become !== undefined ? step.become : legacyBecome;
  const becomeUser = step.becomeUser ?? legacyUser;
  const becomeMethod = step.becomeMethod ?? legacyMethod;

  const fields: StepBecomeFields = {};
  if (become !== undefined) fields.become = become;
  if (becomeUser) fields.becomeUser = becomeUser;
  if (becomeMethod) fields.becomeMethod = becomeMethod;

  return { fields, parameters };
}
