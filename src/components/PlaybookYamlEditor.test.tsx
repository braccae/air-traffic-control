import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { PlaybookYamlEditor } from './PlaybookYamlEditor.tsx';
import type { PlaybookYamlEditorProps } from './PlaybookYamlEditor.tsx';

// No jsdom / testing-library in this repo: the component is exercised through
// react-dom/server. Under SSR there are no DOM refs and no events, so useRef
// returns { current: null } and the scroll/keydown handlers never run. Only
// render-time behaviour driven by props is covered here.
const render = (props: PlaybookYamlEditorProps) =>
  renderToString(<PlaybookYamlEditor {...props} />);

// Gutter line numbers render as bare <div>N</div>; the gutter container itself
// and the root both carry classes, so a bare tag match only hits the numbers.
const gutterNumbers = (html: string): number[] =>
  Array.from(html.matchAll(/<div>(\d+)<\/div>/g), match => Number(match[1]));

const textareaContent = (html: string): string | null => {
  const match = html.match(/<textarea[^>]*>([\s\S]*?)<\/textarea>/);
  return match ? match[1] : null;
};

const textareaAttrs = (html: string): string => {
  const match = html.match(/<textarea([^>]*)>/);
  return match ? match[1] : '';
};

test('renders the empty editor with a single gutter line and an empty textarea', () => {
  const html = render({ value: '', onChange: () => {} });

  assert.ok(html.includes('data-testid="playbook-yaml-editor"'));
  assert.deepEqual(gutterNumbers(html), [1], 'empty value still shows line 1');
  assert.equal(textareaContent(html), '', 'textarea has no text');
  assert.equal(html.match(/<textarea/g)?.length, 1, 'exactly one textarea');
});

test('renders a single-line value with one gutter number', () => {
  const html = render({ value: 'hosts: all', onChange: () => {} });

  assert.deepEqual(gutterNumbers(html), [1]);
  assert.equal(textareaContent(html), 'hosts: all');
});

test('numbers every line of a multiline value in order', () => {
  const html = render({ value: 'a\nb\nc', onChange: () => {} });

  assert.deepEqual(gutterNumbers(html), [1, 2, 3]);
  assert.equal(textareaContent(html), 'a\nb\nc');
});

test('a trailing newline counts as an extra line', () => {
  assert.deepEqual(gutterNumbers(render({ value: 'a\n', onChange: () => {} })), [1, 2]);
  assert.deepEqual(gutterNumbers(render({ value: 'a\nb\n', onChange: () => {} })), [1, 2, 3]);
});

test('line numbering is not capped for long documents', () => {
  const lines = Array.from({ length: 42 }, (_, index) => `line_${index + 1}: value`);
  const html = render({ value: lines.join('\n'), onChange: () => {} });

  assert.deepEqual(
    gutterNumbers(html),
    Array.from({ length: 42 }, (_, index) => index + 1)
  );
});

test('renders the placeholder only when one is provided', () => {
  const withPlaceholder = render({
    value: '',
    onChange: () => {},
    placeholder: 'Write YAML here',
  });
  assert.ok(textareaAttrs(withPlaceholder).includes('placeholder="Write YAML here"'));

  const withoutPlaceholder = render({ value: '', onChange: () => {} });
  assert.ok(!withoutPlaceholder.includes('placeholder='));
});

test('readOnly is reflected on the textarea and defaults to false', () => {
  const readOnly = textareaAttrs(render({ value: 'a: 1', onChange: () => {}, readOnly: true }));
  assert.ok(/readonly=""/i.test(readOnly), 'readOnly true renders the attribute');

  const editable = textareaAttrs(render({ value: 'a: 1', onChange: () => {}, readOnly: false }));
  assert.ok(!/readonly/i.test(editable), 'readOnly false omits the attribute');

  const omitted = textareaAttrs(render({ value: 'a: 1', onChange: () => {} }));
  assert.ok(!/readonly/i.test(omitted), 'omitted readOnly defaults to editable');
});

test('wires the textarea with the value, spellcheck off and editor classes', () => {
  const html = render({ value: 'tasks: []', onChange: () => {} });
  const attrs = textareaAttrs(html);

  assert.equal(textareaContent(html), 'tasks: []', 'value is rendered as textarea text');
  assert.ok(/spellcheck="false"/i.test(attrs));
  assert.ok(attrs.includes('font-mono'), 'monospace editor font');
  assert.ok(attrs.includes('bg-[#0a0d1f]'), 'editor background');
  assert.ok(attrs.includes('text-[#dfe1fa]'), 'editor text colour');
  assert.ok(attrs.includes('resize-none'));
  assert.ok(attrs.includes('overflow-y-auto'));

  // The gutter and the textarea are both children of the root element.
  assert.ok(html.includes('data-testid="playbook-yaml-editor"'));
  assert.ok(html.includes('w-12 bg-[#0c0f24]'), 'gutter is rendered');
  assert.equal(html.match(/<textarea/g)?.length, 1);
  assert.ok(html.endsWith('</textarea></div>'), 'textarea is the last child of the root');
});

test('onChange is only wired to events and never called during render', () => {
  let calls = 0;
  const onChange = () => {
    calls += 1;
  };

  render({ value: 'a: 1', onChange, readOnly: true });
  render({ value: 'a: 1\nb: 2', onChange });

  assert.equal(calls, 0, 'SSR never dispatches change events');
});

test('escapes YAML text so it round-trips through renderToString', () => {
  const value = `a: "<tag>" & 'x'`;
  const html = render({ value, onChange: () => {} });

  assert.equal(textareaContent(html), 'a: &quot;&lt;tag&gt;&quot; &amp; &#x27;x&#x27;');
  assert.ok(!html.includes('<tag>'), 'raw markup is not emitted');
  assert.deepEqual(gutterNumbers(html), [1]);
});
