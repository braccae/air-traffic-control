import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { DatacenterClockPage } from './DatacenterClockPage.tsx';
import { GlobalSettingsPanel } from './GlobalSettingsPanel.tsx';
import type { GlobalSettingsPage } from '../types/index.ts';

/** Mirrors the page the daemon renders for system/clock (settingsframework). */
const clockSettingsPage: GlobalSettingsPage = {
  id: 'system/clock',
  title: 'Clock & Time Sync Defaults',
  icon: 'sync',
  description: 'Datacenter-wide timezone default and manual clock-change guard.',
  order: 20,
  fields: [
    {
      name: 'defaultTimezone',
      label: 'Default Timezone',
      type: 'string',
      placeholder: 'UTC',
      description: 'IANA timezone used when set-timezone is invoked without one.',
      default: 'UTC',
    },
    {
      name: 'allowManualTimeSet',
      label: 'Allow Manual Clock Changes',
      type: 'bool',
      description: 'Permits the dangerous set-time action to change the host clock by hand.',
      default: false,
    },
  ],
  values: { defaultTimezone: 'UTC', allowManualTimeSet: false },
};

test('clock settings page renders its loading shell before the daemon answers', () => {
  // SSR never runs effects, so the initial loading state is what renders.
  const html = renderToString(React.createElement(DatacenterClockPage));
  assert.ok(html.includes('Loading clock'));
  assert.ok(!html.includes('Default Timezone'));
});

test('GlobalSettingsPanel renders both clock fields from the fixture schema', () => {
  const html = renderToString(
    React.createElement(GlobalSettingsPanel, { page: clockSettingsPage })
  );

  // Both schema labels appear.
  assert.ok(html.includes('Default Timezone'));
  assert.ok(html.includes('Allow Manual Clock Changes'));

  // The timezone default is the input's value.
  assert.match(html, /<input type="text"[^>]*aria-label="Default Timezone" value="UTC"\/>/);

  // The bool renders its value-derived Disabled text when false...
  assert.match(html, /<input type="checkbox"[^>]*aria-label="Allow Manual Clock Changes"\/>/);
  assert.ok(html.includes('Disabled'));

  // ...and Enabled when the daemon reports it on.
  const enabledHtml = renderToString(
    React.createElement(GlobalSettingsPanel, {
      page: {
        ...clockSettingsPage,
        values: { defaultTimezone: 'America/New_York', allowManualTimeSet: true },
      },
    })
  );
  assert.match(enabledHtml, /<input type="text"[^>]*aria-label="Default Timezone" value="America\/New_York"\/>/);
  assert.match(enabledHtml, /<input type="checkbox"[^>]*aria-label="Allow Manual Clock Changes" checked=""/);
  assert.ok(enabledHtml.includes('Enabled'));
});
