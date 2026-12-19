import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ClientSettingsModal, type ClientSettingsModalProps } from './ClientSettingsModal.tsx';
import { ACCENT_PRESETS, type AccentColor } from '../../utils/themeManager.ts';

const renderModal = (overrides: Partial<ClientSettingsModalProps> = {}): string => {
  const props: ClientSettingsModalProps = {
    isOpen: true,
    onClose: () => {},
    onSelectTheme: () => {},
    accentColor: 'blue',
    onSelectAccentColor: () => {},
    highContrast: false,
    onToggleHighContrast: () => {},
    ...overrides,
  };

  // SSR inserts `<!-- -->` between adjacent text nodes and expressions.
  return renderToStaticMarkup(React.createElement(ClientSettingsModal, props)).replace(/<!-- -->/g, '');
};

const countOccurrences = (haystack: string, needle: string): number =>
  haystack.split(needle).length - 1;

const buttonAround = (html: string, needle: string): string => {
  const idx = html.indexOf(needle);
  assert.ok(idx >= 0, `Expected markup to contain "${needle}"`);
  return html.slice(html.lastIndexOf('<button', idx), html.indexOf('</button>', idx));
};

const labelAround = (html: string, needle: string): string => {
  const idx = html.indexOf(needle);
  assert.ok(idx >= 0, `Expected markup to contain "${needle}"`);
  return html.slice(html.lastIndexOf('<label', idx), html.indexOf('</label>', idx));
};

const THEME_CARDS = [
  { id: 'system', title: 'System Default' },
  { id: 'macchiato', title: 'Catppuccin Macchiato' },
  { id: 'latte', title: 'Catppuccin Latte' },
] as const;

const WIDTHS = ['compact', 'normal', 'wide'] as const;

test('ClientSettingsModal renders nothing when isOpen is false', () => {
  const html = renderModal({
    isOpen: false,
    themeChoice: 'system',
    highContrast: true,
    onToggleReduceMotion: () => {},
    onSelectSubSidebarWidth: () => {},
  });

  assert.strictEqual(html, '', 'Closed modal must render empty string');
});

test('ClientSettingsModal renders the shell, header close button and footer Done button when open', () => {
  const html = renderModal();

  assert.ok(html.includes('Client Settings &amp; Preferences'), 'Must contain modal title');
  assert.ok(html.includes('Theme Selection'), 'Must contain theme section header');
  assert.ok(html.includes('Accent Color Customization'), 'Must contain accent section header');
  assert.ok(html.includes('Display &amp; Accessibility'), 'Must contain display section');
  assert.ok(html.includes('Terminal Engine: libghostty WASM (v0.4.0)'), 'Must contain engine spec');
  assert.ok(html.includes('Air Traffic Control'), 'Must contain client name');
  assert.ok(html.includes('title="Close client settings (Esc)"'), 'Header close button must be present');
  assert.ok(html.includes('>Done</button>'), 'Footer Done button must be present');
  assert.strictEqual(
    countOccurrences(html, '<button'),
    countOccurrences(html, 'type="button"'),
    'Every rendered button must be an explicit non-submit button'
  );
});

test('ClientSettingsModal resolves the active theme badge from themeChoice, then theme, then system', () => {
  assert.ok(
    renderModal({ themeChoice: 'macchiato', theme: 'latte' }).includes('Active: macchiato'),
    'themeChoice must win over theme'
  );
  assert.ok(
    renderModal({ theme: 'latte' }).includes('Active: latte'),
    'theme must be used when themeChoice is absent'
  );
  assert.ok(renderModal().includes('Active: system'), 'Must fall back to system');
});

test('ClientSettingsModal marks exactly one theme card as selected', () => {
  for (const selected of THEME_CARDS) {
    const html = renderModal({ themeChoice: selected.id });

    assert.ok(html.includes(`Active: ${selected.id}`), `Badge must show ${selected.id}`);
    assert.strictEqual(countOccurrences(html, 'check_circle'), 1, 'Only one theme may be checked');

    for (const card of THEME_CARDS) {
      const markup = buttonAround(html, card.title);
      if (card.id === selected.id) {
        assert.ok(markup.includes('check_circle'), `${card.id} must show the check icon`);
        assert.ok(markup.includes('border-[#8aadf4]'), `${card.id} must show the selected border`);
        assert.ok(markup.includes('bg-[#1e2338]'), `${card.id} must show the selected background`);
      } else {
        assert.ok(!markup.includes('check_circle'), `${card.id} must not show the check icon`);
        assert.ok(!markup.includes('border-[#8aadf4]'), `${card.id} must not show the selected border`);
        assert.ok(markup.includes('bg-[#171a2d]'), `${card.id} must show the idle background`);
      }
    }
  }
});

test('ClientSettingsModal renders every accent preset and marks only the selected one', () => {
  for (const preset of ACCENT_PRESETS) {
    const html = renderModal({ accentColor: preset.id });

    assert.ok(html.includes(`Active: ${preset.id}`), `Badge must show ${preset.id}`);
    assert.strictEqual(countOccurrences(html, '>check</span>'), 1, 'Only one accent may be checked');

    for (const candidate of ACCENT_PRESETS) {
      const markup = buttonAround(html, candidate.label);
      assert.ok(markup.includes(candidate.label), `Must contain label: ${candidate.label}`);
      assert.ok(markup.includes(candidate.hexDark), `Must contain hex: ${candidate.hexDark}`);
      if (candidate.id === preset.id) {
        assert.ok(markup.includes('>check</span>'), `${candidate.id} must show the check icon`);
        assert.ok(markup.includes('border-[#8cd6cb]'), `${candidate.id} must show the selected ring`);
      } else {
        assert.ok(!markup.includes('>check</span>'), `${candidate.id} must not show the check icon`);
        assert.ok(!markup.includes('border-[#8cd6cb]'), `${candidate.id} must not show the selected ring`);
      }
    }
  }
});

test('ClientSettingsModal selects no accent preset when accentColor is not a known preset id', () => {
  const html = renderModal({ accentColor: 'magenta' as AccentColor });

  assert.ok(html.includes('Active: magenta'));
  assert.strictEqual(countOccurrences(html, '>check</span>'), 0, 'No accent may be checked');
  for (const preset of ACCENT_PRESETS) {
    assert.ok(
      !buttonAround(html, preset.label).includes('border-[#8cd6cb]'),
      `${preset.id} must not show the selected ring`
    );
  }
});

test('ClientSettingsModal reflects highContrast in the High Contrast checkbox', () => {
  const on = labelAround(renderModal({ highContrast: true }), 'High Contrast Borders');
  const off = labelAround(renderModal({ highContrast: false }), 'High Contrast Borders');

  assert.ok(on.includes('checked=""'), 'Checkbox must be checked when highContrast is true');
  assert.ok(!off.includes('checked'), 'Checkbox must be unchecked when highContrast is false');
});

test('ClientSettingsModal renders the sub-sidebar width control only when its handler is provided', () => {
  assert.ok(!renderModal().includes('Sub-Sidebar Width'), 'Block must be absent without a handler');

  const defaulted = renderModal({ onSelectSubSidebarWidth: () => {} });
  assert.ok(defaulted.includes('Sub-Sidebar Width'), 'Block must be present with a handler');
  assert.ok(
    buttonAround(defaulted, '>normal</button>').includes('font-bold'),
    'Default width must be normal'
  );

  for (const selected of WIDTHS) {
    const html = renderModal({ onSelectSubSidebarWidth: () => {}, subSidebarWidth: selected });
    for (const width of WIDTHS) {
      const markup = buttonAround(html, `>${width}</button>`);
      if (width === selected) {
        assert.ok(markup.includes('bg-[#26293c]'), `${width} must show the active background`);
        assert.ok(markup.includes('text-[#8cd6cb]'), `${width} must show the active text`);
        assert.ok(markup.includes('font-bold'), `${width} must show the active weight`);
      } else {
        assert.ok(markup.includes('text-[#8d909b]'), `${width} must show the idle text`);
        assert.ok(markup.includes('hover:text-[#dfe1fa]'), `${width} must show the hover text`);
        assert.ok(!markup.includes('font-bold'), `${width} must not show the active weight`);
      }
    }
  }
});

test('ClientSettingsModal renders the Reduce Pulse control only when a motion handler exists', () => {
  assert.ok(!renderModal().includes('Reduce Pulse Animations'), 'Section must be absent without handlers');

  const legacyOnly = renderModal({ onToggleReduceMotion: () => {} });
  assert.ok(legacyOnly.includes('Reduce Pulse Animations'), 'onToggleReduceMotion must render it');

  const aliasOnly = renderModal({ onToggleReducedMotion: () => {} });
  assert.ok(aliasOnly.includes('Reduce Pulse Animations'), 'onToggleReducedMotion must render it');

  const both = renderModal({ onToggleReduceMotion: () => {}, onToggleReducedMotion: () => {} });
  assert.strictEqual(countOccurrences(both, 'Reduce Pulse Animations'), 1, 'Alias must not duplicate it');
});

test('ClientSettingsModal resolves the Reduce Pulse checkbox from reducedMotion, then reduceMotion', () => {
  const fromLegacy = labelAround(
    renderModal({ onToggleReduceMotion: () => {}, reduceMotion: true }),
    'Reduce Pulse Animations'
  );
  assert.ok(fromLegacy.includes('checked=""'), 'reduceMotion true must check the box');

  const fromAlias = labelAround(
    renderModal({ onToggleReduceMotion: () => {}, reducedMotion: true }),
    'Reduce Pulse Animations'
  );
  assert.ok(fromAlias.includes('checked=""'), 'reducedMotion true must check the box');

  const aliasOverrides = labelAround(
    renderModal({ onToggleReduceMotion: () => {}, reduceMotion: true, reducedMotion: false }),
    'Reduce Pulse Animations'
  );
  assert.ok(!aliasOverrides.includes('checked'), 'reducedMotion false must win over reduceMotion true');

  const defaulted = labelAround(
    renderModal({ onToggleReduceMotion: () => {} }),
    'Reduce Pulse Animations'
  );
  assert.ok(!defaulted.includes('checked'), 'Checkbox must default to unchecked');
});
