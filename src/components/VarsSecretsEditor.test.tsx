import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { VarsSecretsEditor } from './VarsSecretsEditor.tsx';
import type { VarsSecretsEditorProps } from './VarsSecretsEditor.tsx';

// No jsdom / testing-library in this repo: components are exercised through
// react-dom/server. Under SSR there are no DOM refs, no events and useEffect
// bodies never run, so only render-time behaviour driven by props is covered.
const render = (props: VarsSecretsEditorProps = {}) =>
  renderToString(<VarsSecretsEditor {...props} />);

// React inserts <!-- --> between adjacent text nodes; strip it so assertions
// can match the visible text.
const visibleText = (html: string) => html.replace(/<!-- -->/g, '');

const countOccurrences = (html: string, needle: string) =>
  html.split(needle).length - 1;

// Each YAML gutter line renders as <div class="leading-5 h-5">N</div>.
const gutterLineCount = (html: string) => countOccurrences(html, 'leading-5 h-5');

const ALL_TYPES_YAML = `plain_string: hello
numeric_value: 42
bool_true: true
bool_false: false
secret_plain: hush
secret_vault: $ANSIBLE_VAULT;1.1;AES256
list_value:
  - alpha
  - beta
`;

test('renders the empty structured state by default', () => {
  const html = render();
  const text = visibleText(html);

  assert.ok(html.includes('No variables defined'));
  assert.ok(html.includes('Create First Variable'));
  assert.ok(text.includes('0 variables'));
  assert.ok(text.includes('Mode: Structured Table'));
  assert.ok(text.includes('0 entries'));
  assert.ok(html.includes('placeholder="Filter variables..."'));
  assert.ok(html.includes('+ Add Variable'));
  assert.ok(html.includes('Structured UI'));
  assert.ok(html.includes('Raw YAML'));
  assert.ok(!html.includes('<table'), 'no table is rendered without variables');
  assert.ok(!html.includes('title="Delete variable"'));
});

test('readOnly hides every mutation control in the empty state', () => {
  const html = render({ readOnly: true });

  assert.ok(html.includes('No variables defined'));
  assert.ok(!html.includes('+ Add Variable'));
  assert.ok(!html.includes('Create First Variable'));
  assert.ok(html.includes('Structured UI'), 'mode toggle stays available');
});

test('renders every structured value editor arm from yamlContent', () => {
  const html = render({ yamlContent: ALL_TYPES_YAML });
  const text = visibleText(html);

  // One row per variable, with the key rendered into its input.
  assert.ok(text.includes('7 variables'));
  assert.ok(text.includes('7 entries'));
  for (const key of [
    'plain_string',
    'numeric_value',
    'bool_true',
    'bool_false',
    'secret_plain',
    'secret_vault',
    'list_value',
  ]) {
    assert.ok(html.includes(`value="${key}"`), `key input for ${key}`);
  }

  // All four type options are offered on every row.
  assert.ok(html.includes('>String</option>'));
  assert.ok(html.includes('>Number</option>'));
  assert.ok(html.includes('>Boolean</option>'));
  assert.ok(html.includes('>Secret / Vault</option>'));
  assert.equal(countOccurrences(html, '>String</option>'), 7);

  // Boolean arm: on and off toggles render their state label and classes.
  assert.ok(html.includes('translate-x-5'));
  assert.ok(html.includes('translate-x-0'));
  assert.ok(html.includes('bg-[#8cd6cb]'));
  assert.ok(html.includes('bg-[#313447]'));
  assert.ok(html.includes('>true</span>'));
  assert.ok(html.includes('>false</span>'));

  // Number arm.
  assert.equal(countOccurrences(html, 'type="number"'), 1);
  assert.ok(html.includes('value="42"'));

  // Secret arm: masked inputs with the reveal affordance and the badges.
  assert.equal(countOccurrences(html, 'type="password"'), 2);
  assert.equal(countOccurrences(html, 'title="Reveal secret"'), 2);
  assert.ok(!html.includes('title="Mask secret"'));
  assert.ok(html.includes('placeholder="Secret value / token"'));
  assert.ok(html.includes('>Secret</span>'));
  assert.ok(html.includes('>Vault Encrypted</span>'));

  // Array arm.
  assert.ok(html.includes('placeholder="comma, separated, items"'));
  assert.ok(html.includes('value="alpha, beta"'));
  assert.ok(text.includes('List items (2)'));

  // Plain string arm.
  assert.ok(html.includes('placeholder="Value"'));
  assert.ok(html.includes('value="hello"'));
});

test('renders the same value arms from the value prop', () => {
  const html = render({
    value: { plain: 'x', count: 3, flag: true, db_password: 'pw', items: ['a', 'b'] },
  });
  const text = visibleText(html);

  assert.ok(text.includes('5 variables'));
  for (const key of ['plain', 'count', 'flag', 'db_password', 'items']) {
    assert.ok(html.includes(`value="${key}"`), `key input for ${key}`);
  }
  assert.ok(html.includes('type="number"'));
  assert.ok(html.includes('value="3"'));
  assert.ok(html.includes('>true</span>'));
  assert.ok(html.includes('type="password"'));
  assert.ok(html.includes('value="pw"'));
  assert.ok(text.includes('List items (2)'));
});

test('yamlContent takes precedence over value for the initial state', () => {
  const html = render({ yamlContent: 'from_yaml: yes', value: { from_value: 1 } });

  assert.ok(html.includes('value="from_yaml"'));
  assert.ok(!html.includes('value="from_value"'));
});

test('malformed JSON-ish yamlContent keeps the raw text with no structured vars', () => {
  const malformed = '{bad}';

  const structured = render({ yamlContent: malformed });
  assert.ok(structured.includes('No variables defined'));
  assert.ok(visibleText(structured).includes('0 variables'));

  const yaml = render({ yamlContent: malformed, defaultMode: 'yaml' });
  assert.ok(yaml.includes(malformed), 'raw text is kept in the YAML editor');
  assert.equal(gutterLineCount(yaml), 1);
});

test('an unparseable YAML fragment falls back to the lenient line parser', () => {
  // parseYamlToVars never reports errors for this input; it keeps one entry
  // with the raw value, so VarsSecretsEditor keeps it too rather than
  // silently dropping it.
  const html = render({ yamlContent: 'key: [unclosed' });
  const text = visibleText(html);

  assert.ok(text.includes('1 variable'));
  assert.ok(html.includes('value="key"'));
  assert.ok(html.includes('value="[unclosed"'));
});

test('renders the title and both compact class branches', () => {
  const withTitle = render({ title: 'Group Vars', compact: true });
  assert.ok(withTitle.includes('title="Group Vars">Group Vars</span>'));

  const withoutTitle = render({ compact: false });
  assert.ok(!withoutTitle.includes('>Group Vars</span>'));
  // Both compact branches resolve to text-xs today; assert the class is there.
  assert.ok(withTitle.includes('select-text text-xs'));
  assert.ok(withoutTitle.includes('select-text text-xs'));
});

test('renders rows read-only with disabled inputs and no action column', () => {
  const html = render({ yamlContent: ALL_TYPES_YAML, readOnly: true });

  assert.ok(html.includes('<th class="py-2 px-3 font-semibold">Value</th>'));
  assert.ok(!html.includes('>Action</th>'));
  assert.ok(!html.includes('title="Delete variable"'));
  assert.ok(!html.includes('+ Add Variable'));
  assert.ok(!html.includes('Create First Variable'));
  // key input + type select + value editor for each of the 7 rows.
  assert.equal(countOccurrences(html, 'disabled=""'), 7 * 3);
});

test('renders YAML mode with content, gutter lines and footer', () => {
  const yaml = 'a: 1\nb: 2\n';
  const html = render({ defaultMode: 'yaml', yamlContent: yaml });
  const text = visibleText(html);

  assert.ok(html.includes(yaml));
  assert.equal(gutterLineCount(html), yaml.split('\n').length);
  assert.ok(text.includes('Mode: YAML Stream'));
  assert.ok(text.includes('2 entries'));
  assert.ok(!html.includes('placeholder="Filter variables..."'), 'search is structured-only');
  assert.ok(
    html.includes(
      'bg-[#26293c] text-[#b0c9ff] font-bold shadow-xs" title="Raw YAML Code View"'
    ),
    'Raw YAML toggle is the active one'
  );
});

test('renders YAML mode without content using the --- default document', () => {
  const html = render({ defaultMode: 'yaml' });
  const text = visibleText(html);

  assert.equal(gutterLineCount(html), 2);
  assert.ok(html.includes('>---\n</textarea>'));
  assert.ok(text.includes('Mode: YAML Stream'));
  assert.ok(text.includes('0 entries'));
});

test('renders YAML mode from the value prop and disables the textarea when readOnly', () => {
  const valueHtml = render({ defaultMode: 'yaml', value: { a: 1, b: 'two' } });
  assert.ok(valueHtml.includes('a: 1'));
  assert.ok(valueHtml.includes('b: two'));

  const readOnlyHtml = render({ defaultMode: 'yaml', yamlContent: 'a: 1\n', readOnly: true });
  assert.ok(readOnlyHtml.includes('<textarea disabled=""'));
  assert.ok(!readOnlyHtml.includes('title="Delete variable"'));
});

test('renders one gutter line per YAML line for a multi-line document', () => {
  const yaml = 'alpha: 1\nbeta: 2\ngamma: 3\ndelta: 4\nepsilon: 5';
  const html = render({ defaultMode: 'yaml', yamlContent: yaml });

  assert.equal(gutterLineCount(html), 5);
  assert.equal(gutterLineCount(html), yaml.split('\n').length);
});

test('allowModeToggle false removes both mode buttons in either mode', () => {
  const structured = render({ allowModeToggle: false });
  assert.ok(!structured.includes('Structured UI'));
  assert.ok(!structured.includes('Raw YAML'));

  const yaml = render({ allowModeToggle: false, defaultMode: 'yaml' });
  assert.ok(!yaml.includes('Structured UI'));
  assert.ok(!yaml.includes('Raw YAML'));
});

test('onSave renders the Save button only when not read-only', () => {
  const editable = render({ onSave: () => {} });
  assert.ok(editable.includes('>Save</button>'));

  const readOnly = render({ onSave: () => {}, readOnly: true });
  assert.ok(!readOnly.includes('>Save</button>'));

  const noHandler = render();
  assert.ok(!noHandler.includes('>Save</button>'));
});

test('renders singular and plural variable counts from the parsed content', () => {
  assert.ok(visibleText(render({ yamlContent: 'only_one: 1' })).includes('1 variable'));
  assert.ok(!visibleText(render({ yamlContent: 'only_one: 1' })).includes('1 variables'));
  assert.ok(visibleText(render({ yamlContent: 'a: 1\nb: 2' })).includes('2 variables'));

  const yamlMode = render({ defaultMode: 'yaml', yamlContent: 'only_one: 1' });
  assert.ok(visibleText(yamlMode).includes('1 variable'));
});
