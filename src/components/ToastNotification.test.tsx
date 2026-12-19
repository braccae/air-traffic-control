import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ToastNotification, type ToastItem } from './ToastNotification.tsx';

const noop = () => {};

function render(toasts: ToastItem[], onDismiss: (id: string) => void = noop): string {
  return renderToStaticMarkup(React.createElement(ToastNotification, { toasts, onDismiss }));
}

function toast(overrides: Partial<ToastItem> & Pick<ToastItem, 'id' | 'type' | 'title'>): ToastItem {
  return { ...overrides };
}

function count(haystack: string, needle: string): number {
  return haystack.split(needle).length - 1;
}

const SUCCESS_CLASSES = 'bg-[#0a1a17]/90 border-[#8cd6cb]/40 text-[#8cd6cb]';
const ERROR_CLASSES = 'bg-[#200d11]/90 border-[#ffb4ab]/40 text-[#ffb4ab]';
const WARNING_CLASSES = 'bg-[#1e1708]/90 border-[#ffd97d]/40 text-[#ffd97d]';
const INFO_CLASSES = 'bg-[#101528]/90 border-[#b0c9ff]/40 text-[#b0c9ff]';

test('ToastNotification renders nothing for an empty toast list', () => {
  assert.equal(render([]), '');
});

test('ToastNotification renders the matching icon and color classes for every toast type', () => {
  const html = render([
    toast({ id: 's', type: 'success', title: 'Saved' }),
    toast({ id: 'e', type: 'error', title: 'Failed' }),
    toast({ id: 'w', type: 'warning', title: 'Careful' }),
    toast({ id: 'i', type: 'info', title: 'Heads up' }),
  ]);

  assert.equal(count(html, '>check_circle<'), 1);
  assert.equal(count(html, '>error<'), 1);
  assert.equal(count(html, '>warning<'), 1);
  assert.equal(count(html, '>info<'), 1);

  assert.ok(html.includes(SUCCESS_CLASSES), 'success toast should use the success color classes');
  assert.ok(html.includes(ERROR_CLASSES), 'error toast should use the error color classes');
  assert.ok(html.includes(WARNING_CLASSES), 'warning toast should use the warning color classes');
  assert.ok(html.includes(INFO_CLASSES), 'info toast should use the info color classes');
});

test('ToastNotification renders the title of every toast', () => {
  const html = render([
    toast({ id: 'a', type: 'info', title: 'First title' }),
    toast({ id: 'b', type: 'success', title: 'Second title' }),
    toast({ id: 'c', type: 'error', title: 'Third title' }),
  ]);

  assert.ok(html.includes('First title'));
  assert.ok(html.includes('Second title'));
  assert.ok(html.includes('Third title'));
});

test('ToastNotification renders the optional message only when present', () => {
  const withMessage = render([
    toast({ id: 'm', type: 'info', title: 'With message', message: 'Disk is almost full' }),
  ]);
  assert.ok(withMessage.includes('Disk is almost full'));
  assert.equal(count(withMessage, 'text-[11px] text-[#c3c6d2] mt-0.5'), 1);

  const withoutMessage = render([toast({ id: 'n', type: 'info', title: 'No message' })]);
  assert.equal(count(withoutMessage, 'text-[11px] text-[#c3c6d2] mt-0.5'), 0);
  assert.equal(count(withoutMessage, 'text-[11px]'), 0);
});

test('ToastNotification renders an action button only when actionText and onAction are both set', () => {
  const both = render([
    toast({ id: 'a', type: 'success', title: 'Applied', actionText: 'Undo', onAction: noop }),
  ]);
  assert.match(both, /<button type="button"[^>]*>Undo<\/button>/);
  assert.equal(count(both, '<button'), 2, 'action button plus dismiss button');

  const textOnly = render([
    toast({ id: 'b', type: 'success', title: 'Applied', actionText: 'Undo' }),
  ]);
  assert.equal(textOnly.includes('Undo'), false);
  assert.equal(count(textOnly, '<button'), 1, 'only the dismiss button');

  const handlerOnly = render([
    toast({ id: 'c', type: 'success', title: 'Applied', onAction: noop }),
  ]);
  assert.equal(count(handlerOnly, '<button'), 1, 'only the dismiss button');
});

test('ToastNotification renders one dismiss button per toast', () => {
  for (const toasts of [
    [toast({ id: 'one', type: 'info', title: 'One' })],
    [
      toast({ id: 'one', type: 'info', title: 'One' }),
      toast({ id: 'two', type: 'error', title: 'Two' }),
      toast({ id: 'three', type: 'warning', title: 'Three' }),
    ],
  ]) {
    const html = render(toasts);
    assert.equal(count(html, '✕'), toasts.length);
    assert.equal(count(html, '<button'), toasts.length);
    assert.ok(html.includes('pointer-events-none'), 'container should be non-interactive');
    assert.ok(html.includes('fixed top-12 right-4'), 'container should be positioned');
  }
});
