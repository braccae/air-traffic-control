import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  formatGhosttyBanner,
  formatGhosttyPrompt,
  formatCommandOutputForGhostty,
  applyTerminalInputKey,
  getGhosttyTheme,
  CATPPUCCIN_MACCHIATO_GHOSTTY,
  CATPPUCCIN_LATTE_GHOSTTY,
  evaluateTerminalWSMessage,
  buildTerminalExecPayload,
} from './ghosttyTerminal.ts';
import type { NodeItem } from '../types/index.ts';

const sampleNode: NodeItem = {
  id: 'node-ping',
  name: 'ping',
  shortName: 'ping',
  group: 'tag:host',
  datacenter: 'leo-banjo.ts.net',
  nodeType: 'linux',
  badge: 'SSH',
  badgeColor: 'text-[#8cd6cb]',
  ip: '100.73.87.87',
  port: 22,
  sshUser: 'core',
  authMethod: 'ssh-ed25519 (/run/user/1000/ssh-agent.socket)',
  tags: ['tag:host'],
  sshConnected: true,
  rttMs: '2.1ms',
  tailscaleIp: '100.73.87.87',
  tailscaleHost: 'ping.leo-banjo.ts.net',
  osDescription: 'AlmaLinux 10.2 (Lavender Lion)',
  status: 'online',
  uptime: '27d 14h',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: 'Intel(R) Core(TM) i5-6500 CPU @ 3.20GHz',
    vcpus: 4,
    ramGiB: 16,
    motherboard: 'Dell OptiPlex 7040',
    bios: 'UEFI',
    ipmi: '100.73.87.87',
    ecc: 'N/A',
    secureBoot: 'Enabled',
    iommu: 'Enabled',
  },
};

describe('libghostty (ghostty-web) terminal formatting and input state', () => {
  it('formats ANSI welcome banner and prompt for a target host', () => {
    const banner = formatGhosttyBanner(sampleNode);
    assert.ok(banner.includes('libghostty-vt'));
    assert.ok(banner.includes('core@ping.leo-banjo.ts.net'));
    assert.ok(banner.includes('\r\n'));

    const prompt = formatGhosttyPrompt(sampleNode);
    assert.ok(prompt.includes('core@ping'));
    assert.ok(prompt.endsWith('$ '));
  });

  it('normalizes LF to CRLF for libghostty VT sequences', () => {
    const formatted = formatCommandOutputForGhostty('line1\nline2\r\nline3');
    assert.equal(formatted, 'line1\r\nline2\r\nline3\r\n');
  });

  it('handles interactive line editing, backspace, history navigation, and enter submission', () => {
    let state = {
      buffer: '',
      history: ['uname -a', 'uptime'],
      historyIndex: -1,
    };

    // Type 'id'
    let step = applyTerminalInputKey(state, 'i');
    state = step.nextState;
    assert.equal(state.buffer, 'i');
    assert.equal(step.echo, 'i');

    step = applyTerminalInputKey(state, 'd');
    state = step.nextState;
    assert.equal(state.buffer, 'id');

    // Backspace (\x7f)
    step = applyTerminalInputKey(state, '\x7f');
    state = step.nextState;
    assert.equal(state.buffer, 'i');
    assert.equal(step.echo, '\b \b');

    // Complete 'id' and press Enter (\r)
    state = applyTerminalInputKey(state, 'd').nextState;
    step = applyTerminalInputKey(state, '\r');
    assert.equal(step.submitCommand, 'id');
    assert.equal(step.nextState.buffer, '');
    assert.deepEqual(step.nextState.history, ['uname -a', 'uptime', 'id']);
  });

  it('provides Catppuccin theme definitions for Ghostty matching app color scheme', () => {
    assert.equal(getGhosttyTheme('macchiato').background, '#181926');
    assert.equal(getGhosttyTheme('macchiato').foreground, '#cad3f5');
    assert.equal(getGhosttyTheme('latte').background, '#eff1f5');
    assert.equal(getGhosttyTheme('latte').foreground, '#4c4f69');
    assert.deepEqual(getGhosttyTheme(), CATPPUCCIN_MACCHIATO_GHOSTTY);
    assert.deepEqual(getGhosttyTheme('latte'), CATPPUCCIN_LATTE_GHOSTTY);
  });

  it('tracks PTY liveness across WebSocket frames and builds /api/terminal/exec payloads', () => {
    const okMsg = evaluateTerminalWSMessage(
      { type: 'terminal_data', sessionId: 'sess-1', data: 'core@dev-pc:~$ ' },
      'sess-1',
      false
    );
    assert.equal(okMsg.matchedSession, true);
    assert.equal(okMsg.ptyActive, true);
    assert.equal(okMsg.writeData, 'core@dev-pc:~$ ');
    assert.equal(okMsg.reprompt, false);

    // terminal_output is accepted as an alias for terminal_data.
    const aliasMsg = evaluateTerminalWSMessage(
      { type: 'terminal_output', sessionId: 'sess-1', data: 'ok' },
      'sess-1',
      true
    );
    assert.equal(aliasMsg.matchedSession, true);
    assert.equal(aliasMsg.writeData, 'ok');

    // A spawn error arrives as ordinary output but means the PTY is dead.
    const errMsg = evaluateTerminalWSMessage(
      { type: 'terminal_data', sessionId: 'sess-1', data: '\r\n[pty spawn error: dial tcp refused]\r\n' },
      'sess-1',
      true
    );
    assert.equal(errMsg.matchedSession, true);
    assert.equal(errMsg.ptyActive, false);
    assert.equal(errMsg.reprompt, true);

    const exitMsg = evaluateTerminalWSMessage({ type: 'terminal_exit', sessionId: 'sess-1', code: 1 }, 'sess-1', true);
    assert.equal(exitMsg.ptyActive, false);
    assert.equal(exitMsg.reprompt, true);

    // Frames for another session are ignored and never change local state.
    const otherSess = evaluateTerminalWSMessage({ type: 'terminal_exit', sessionId: 'sess-2', code: 0 }, 'sess-1', true);
    assert.equal(otherSess.matchedSession, false);
    assert.equal(otherSess.ptyActive, true);

    assert.deepEqual(buildTerminalExecPayload('  uname -a  ', 'node-dev-pc'), {
      command: 'uname -a',
      host: 'node-dev-pc',
      nodeId: 'node-dev-pc',
    });
  });

  it('falls back to core/default auth in banner and prompt when node fields are absent', () => {
    const bareNode = { ...sampleNode, sshUser: undefined, authMethod: undefined } as NodeItem;
    const banner = formatGhosttyBanner(bareNode);
    assert.ok(banner.includes('core@ping.leo-banjo.ts.net'));
    assert.ok(banner.includes('ssh-ed25519 (/run/user/1000/ssh-agent.socket)'));
    assert.ok(formatGhosttyPrompt(bareNode).includes('core@ping'));
  });
});

describe('formatCommandOutputForGhostty', () => {
  it('returns an empty string for empty output', () => {
    assert.equal(formatCommandOutputForGhostty(''), '');
  });

  it('does not double a trailing newline and appends one when missing', () => {
    // LF-only input ending in a newline normalizes to a single CRLF terminator.
    assert.equal(formatCommandOutputForGhostty('done\n'), 'done\r\n');
    // Already-CRLF-terminated output is left as-is.
    assert.equal(formatCommandOutputForGhostty('a\r\nb\r\n'), 'a\r\nb\r\n');
    // Output without a terminator gains one.
    assert.equal(formatCommandOutputForGhostty('a\r\nb'), 'a\r\nb\r\n');
    assert.equal(formatCommandOutputForGhostty('no newline'), 'no newline\r\n');
  });
});

describe('applyTerminalInputKey', () => {
  const makeState = (overrides: Partial<{ buffer: string; history: string[]; historyIndex: number }> = {}) => ({
    buffer: '',
    history: [] as string[],
    historyIndex: -1,
    ...overrides,
  });

  it('Ctrl+C clears the buffer, resets history, echoes ^C and submits an empty command', () => {
    const state = makeState({ buffer: 'rm -rf /', history: ['ls'], historyIndex: 0 });
    const step = applyTerminalInputKey(state, '\x03');
    assert.deepEqual(step.nextState, { buffer: '', history: ['ls'], historyIndex: -1 });
    assert.equal(step.echo, '^C\r\n');
    assert.equal(step.submitCommand, '');
    assert.equal(step.clearScreen, undefined);
  });

  it('Ctrl+L clears the buffer and requests a screen clear without echoing', () => {
    const state = makeState({ buffer: 'partial', history: ['ls'], historyIndex: 0 });
    const step = applyTerminalInputKey(state, '\x0c');
    assert.deepEqual(step.nextState, { buffer: '', history: ['ls'], historyIndex: -1 });
    assert.equal(step.clearScreen, true);
    assert.equal(step.echo, undefined);
    assert.equal(step.submitCommand, undefined);
  });

  it('Enter submits trimmed text and appends it to history', () => {
    const state = makeState({ buffer: '  uname -a  ', history: ['ls'], historyIndex: 0 });
    const step = applyTerminalInputKey(state, '\n');
    assert.equal(step.submitCommand, 'uname -a');
    assert.equal(step.echo, '\r\n');
    assert.deepEqual(step.nextState, { buffer: '', history: ['ls', 'uname -a'], historyIndex: -1 });
  });

  it('Enter on an empty or whitespace-only buffer does not append to history', () => {
    const empty = applyTerminalInputKey(makeState({ history: ['ls'] }), '\r');
    assert.equal(empty.submitCommand, '');
    assert.deepEqual(empty.nextState.history, ['ls']);

    const whitespace = applyTerminalInputKey(makeState({ buffer: '   ', history: ['ls'], historyIndex: 0 }), '\r');
    assert.equal(whitespace.submitCommand, '');
    assert.deepEqual(whitespace.nextState, { buffer: '', history: ['ls'], historyIndex: -1 });
  });

  it('Backspace on an empty buffer is a no-op and BS (\\b) deletes like DEL', () => {
    const empty = makeState();
    assert.equal(applyTerminalInputKey(empty, '\x7f').nextState, empty);

    const step = applyTerminalInputKey(makeState({ buffer: 'ab' }), '\b');
    assert.equal(step.nextState.buffer, 'a');
    assert.equal(step.echo, '\b \b');
  });

  it('Up arrow is a no-op with empty history and otherwise recalls entries back to the oldest', () => {
    const empty = makeState();
    assert.equal(applyTerminalInputKey(empty, '\x1b[A').nextState, empty);

    const state = makeState({ buffer: 'ab', history: ['first', 'second'], historyIndex: -1 });
    const recallLast = applyTerminalInputKey(state, '\x1b[A');
    assert.deepEqual(recallLast.nextState, { buffer: 'second', history: ['first', 'second'], historyIndex: 1 });
    // Erases the two-character buffer before printing the recalled line.
    assert.equal(recallLast.echo, '\b \b'.repeat(2) + 'second');

    const recallFirst = applyTerminalInputKey(recallLast.nextState, '\x1b[A');
    assert.equal(recallFirst.nextState.buffer, 'first');
    assert.equal(recallFirst.nextState.historyIndex, 0);

    // Clamps at the oldest entry instead of going negative.
    const clamped = applyTerminalInputKey(recallFirst.nextState, '\x1b[A');
    assert.equal(clamped.nextState.historyIndex, 0);
    assert.equal(clamped.nextState.buffer, 'first');
  });

  it('Up arrow falls back to an empty buffer for an empty recalled entry', () => {
    const step = applyTerminalInputKey(makeState({ history: [''] }), '\x1b[A');
    assert.equal(step.nextState.buffer, '');
    assert.equal(step.nextState.historyIndex, 0);
    assert.equal(step.echo, '');
  });

  it('Down arrow is a no-op at the live prompt and walks forward through history', () => {
    const live = makeState({ history: ['first', 'second'], historyIndex: -1 });
    assert.equal(applyTerminalInputKey(live, '\x1b[B').nextState, live);

    const fromFirst = applyTerminalInputKey(
      makeState({ buffer: 'first', history: ['first', 'second'], historyIndex: 0 }),
      '\x1b[B'
    );
    assert.deepEqual(fromFirst.nextState, { buffer: 'second', history: ['first', 'second'], historyIndex: 1 });
    assert.equal(fromFirst.echo, '\b \b'.repeat('first'.length) + 'second');

    // From the newest entry, Down clears the buffer and returns to the live prompt.
    const clear = applyTerminalInputKey(fromFirst.nextState, '\x1b[B');
    assert.deepEqual(clear.nextState, { buffer: '', history: ['first', 'second'], historyIndex: -1 });
    assert.equal(clear.echo, '\b \b'.repeat('second'.length));
  });

  it('Down arrow falls back to an empty buffer for an empty next entry', () => {
    const step = applyTerminalInputKey(makeState({ buffer: 'a', history: ['a', ''], historyIndex: 0 }), '\x1b[B');
    assert.equal(step.nextState.buffer, '');
    assert.equal(step.nextState.historyIndex, 1);
    assert.equal(step.echo, '\b \b');
  });

  it('ignores escape sequences other than Up and Down', () => {
    const state = makeState({ buffer: 'x' });
    assert.equal(applyTerminalInputKey(state, '\x1b[C').nextState, state);
    assert.equal(applyTerminalInputKey(state, '\x1b[1;5A').nextState, state);
    assert.equal(applyTerminalInputKey(state, '\x1b').nextState, state);
  });

  it('appends printable and pasted text, turning embedded newlines into spaces', () => {
    const typed = applyTerminalInputKey(makeState({ buffer: 'ec' }), 'ho hi');
    assert.equal(typed.nextState.buffer, 'echo hi');
    assert.equal(typed.echo, 'ho hi');

    const pasted = applyTerminalInputKey(makeState(), 'line1\r\nline2\n\nline3');
    assert.equal(pasted.nextState.buffer, 'line1 line2 line3');
    assert.equal(pasted.echo, 'line1 line2 line3');
  });
});

describe('Ghostty theme constants', () => {
  const themeFields = [
    'background',
    'foreground',
    'cursor',
    'cursorAccent',
    'selectionBackground',
    'selectionForeground',
    'black',
    'red',
    'green',
    'yellow',
    'blue',
    'magenta',
    'cyan',
    'white',
    'brightBlack',
    'brightRed',
    'brightGreen',
    'brightYellow',
    'brightBlue',
    'brightMagenta',
    'brightCyan',
    'brightWhite',
  ] as const;

  it('defines every required and optional color on both themes', () => {
    for (const theme of [CATPPUCCIN_MACCHIATO_GHOSTTY, CATPPUCCIN_LATTE_GHOSTTY]) {
      for (const field of themeFields) {
        assert.match(theme[field] ?? '', /^#[0-9a-f]{6}$/, `${field} should be a hex color`);
      }
    }
    assert.notDeepEqual(CATPPUCCIN_MACCHIATO_GHOSTTY, CATPPUCCIN_LATTE_GHOSTTY);
  });

  it('falls back to the macchiato theme for null or unknown names', () => {
    assert.equal(getGhosttyTheme(null), CATPPUCCIN_MACCHIATO_GHOSTTY);
    assert.equal(getGhosttyTheme('frappe'), CATPPUCCIN_MACCHIATO_GHOSTTY);
    assert.equal(getGhosttyTheme('latte'), CATPPUCCIN_LATTE_GHOSTTY);
  });
});

describe('evaluateTerminalWSMessage edge frames', () => {
  it('ignores null, undefined and unknown-type frames for the active session', () => {
    assert.deepEqual(evaluateTerminalWSMessage(null, 'sess-1', true), { matchedSession: false, ptyActive: true });
    assert.deepEqual(evaluateTerminalWSMessage(undefined, 'sess-1', false), {
      matchedSession: false,
      ptyActive: false,
    });
    assert.deepEqual(evaluateTerminalWSMessage({ type: 'terminal_resize', sessionId: 'sess-1' }, 'sess-1', true), {
      matchedSession: false,
      ptyActive: true,
    });
  });

  it('treats non-string terminal data as empty output', () => {
    const result = evaluateTerminalWSMessage({ type: 'terminal_data', sessionId: 'sess-1' }, 'sess-1', false);
    assert.equal(result.matchedSession, true);
    assert.equal(result.ptyActive, true);
    assert.equal(result.writeData, '');
    assert.equal(result.reprompt, false);
  });
});
