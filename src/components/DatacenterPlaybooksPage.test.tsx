import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  DatacenterPlaybooksPage,
  isProtectedPlaybookName,
  normalizeNewPlaybookName,
  isValidNewPlaybookName,
} from './DatacenterPlaybooksPage.tsx';

// No jsdom / testing-library in this repo: the page is exercised through
// react-dom/server. Under SSR effects never run, so the playbook list, editors,
// create/delete/run forms and syntax/run results never render, and every
// click/effect handler is unreachable. Only the initial shell and the exported
// pure helpers can execute here.
const render = (showHeader?: boolean, onQueueChanged?: () => void) =>
  renderToStaticMarkup(
    <DatacenterPlaybooksPage showHeader={showHeader} onQueueChanged={onQueueChanged} />
  );

test('renders the page shell with the header block and loading state by default', () => {
  const html = render();

  assert.ok(html.includes('data-testid="datacenter-playbooks-page"'), 'page root is rendered');
  assert.ok(html.includes('id="datacenter-playbook-editor"'), 'editor root id is rendered');
  assert.ok(html.includes('Ansible Playbooks'), 'default header shows the page title');
  assert.ok(
    html.includes('Playbooks are real YAML files in'),
    'default header shows the description'
  );
  assert.ok(html.includes('source: ansible/playbooks/'), 'repository source is named');
  assert.ok(html.includes('repository unavailable'), 'no fabricated playbook count before loading');
  assert.ok(html.includes('Reading playbook repository…'), 'list shows its loading state');
  assert.ok(html.includes('Loading playbook…'), 'editor shows its loading state');
  assert.ok(html.includes('No playbook selected'), 'footer reports no selection');
  assert.ok(html.includes('Writes go to /api/playbooks'), 'footer reports the write endpoint');
});

test('showHeader={false} drops exactly the title block but keeps the shell', () => {
  const withHeader = render(true);
  const withoutHeader = render(false);

  assert.ok(withoutHeader.includes('data-testid="datacenter-playbooks-page"'), 'page root remains');
  assert.ok(withoutHeader.includes('id="datacenter-playbook-editor"'), 'editor root remains');
  assert.ok(!withoutHeader.includes('Ansible Playbooks'), 'title is omitted');
  assert.ok(
    !withoutHeader.includes('Playbooks are real YAML files in'),
    'description paragraph is omitted'
  );
  assert.ok(withoutHeader.includes('source: ansible/playbooks/'), 'toolbar still renders');
  assert.ok(withoutHeader.includes('Reading playbook repository…'), 'list still renders');
  assert.ok(withHeader.length > withoutHeader.length, 'noHeader markup is the shorter one');
  // The title <h2> and description <p> are the only header-gated nodes.
  const stripped = withHeader
    .replace(/<h2[^>]*>Ansible Playbooks<\/h2>/, '')
    .replace(/<p class="[^"]*">Playbooks are real YAML files in[\s\S]*?<\/p>/, '');
  assert.equal(stripped, withoutHeader, 'noHeader is exactly the header block shorter');
});

test('initial shell disables state-dependent actions and shows the run defaults', () => {
  const html = render();

  assert.ok(html.includes('data-testid="playbook-editor-mode"'), 'mode switch is rendered');
  assert.ok(html.includes('aria-label="Editor mode"'), 'mode switch is labelled');
  assert.ok(html.includes('data-mode="yaml"'));
  assert.ok(html.includes('data-mode="visual"'));
  assert.ok(html.includes('placeholder="all"'), 'run limit defaults to all');
  assert.ok(html.includes('value="all"'), 'run limit input is seeded with all');
  assert.ok(html.includes('placeholder="(none)"'), 'run tags default to none');
  assert.ok(html.includes('--check (dry run)'));
  assert.ok(!html.includes('checked=""'), 'check mode starts unchecked');
  // Every action that needs a loaded playbook is disabled in the shell.
  assert.equal(html.match(/disabled=""/g)?.length, 6, 'Save, YAML, Fields, Syntax, Queue, Run disabled');
  assert.ok(!html.includes('Unsaved Changes'));
  assert.ok(!html.includes('Protected'));
});

test('passing a no-op onQueueChanged does not change the markup', () => {
  const plain = render();
  const withCallback = render(true, () => {});

  assert.equal(withCallback, plain);
});

test('the same props render deterministically', () => {
  const first = render(false, () => {});
  const second = render(false, () => {});

  assert.equal(first, second);
});

test('isProtectedPlaybookName only protects the root site playbooks', () => {
  assert.equal(isProtectedPlaybookName('site.yml'), true);
  assert.equal(isProtectedPlaybookName('site.yaml'), true);

  assert.equal(isProtectedPlaybookName(''), false);
  assert.equal(isProtectedPlaybookName('other.yml'), false);
  assert.equal(isProtectedPlaybookName('Site.yml'), false, 'names are case-sensitive');
  assert.equal(isProtectedPlaybookName('site.yml.bak'), false);
  assert.equal(isProtectedPlaybookName('nested/site.yml'), false);
});

test('normalizeNewPlaybookName trims, keeps known extensions and appends .yml otherwise', () => {
  assert.equal(normalizeNewPlaybookName('foo'), 'foo.yml');
  assert.equal(normalizeNewPlaybookName('  foo  '), 'foo.yml', 'input is trimmed');
  assert.equal(normalizeNewPlaybookName('foo.yml'), 'foo.yml');
  assert.equal(normalizeNewPlaybookName('foo.yaml'), 'foo.yaml');
  assert.equal(normalizeNewPlaybookName(' foo.yaml '), 'foo.yaml', 'suffix survives trimming');
  assert.equal(normalizeNewPlaybookName('a.b.yaml'), 'a.b.yaml');
  assert.equal(normalizeNewPlaybookName('foo.YML'), 'foo.YML.yml', 'extension match is case-sensitive');
  assert.equal(normalizeNewPlaybookName('.hidden'), '.hidden.yml');

  assert.equal(normalizeNewPlaybookName(''), '');
  assert.equal(normalizeNewPlaybookName('   '), '');
  assert.equal(normalizeNewPlaybookName('\t\n'), '');
});

test('isValidNewPlaybookName accepts yml/yaml filenames and rejects unsafe ones', () => {
  assert.equal(isValidNewPlaybookName('site.yml'), true);
  assert.equal(isValidNewPlaybookName('deploy-app_1.2.yaml'), true);
  assert.equal(isValidNewPlaybookName('a.yml'), true);

  assert.equal(isValidNewPlaybookName(''), false);
  assert.equal(isValidNewPlaybookName('foo'), false, 'extension is required');
  assert.equal(isValidNewPlaybookName('foo.txt'), false);
  assert.equal(isValidNewPlaybookName('a b.yml'), false, 'spaces are rejected');
  assert.equal(isValidNewPlaybookName('a/b.yml'), false, 'slashes are rejected');
  assert.equal(isValidNewPlaybookName('..yml'), false, '.. is rejected');
  assert.equal(isValidNewPlaybookName('a..yml'), false, '.. anywhere is rejected');
  assert.equal(isValidNewPlaybookName('.hidden.yml'), false, 'leading dot is rejected');
  assert.equal(isValidNewPlaybookName('foo.yml.bak'), false);
  assert.equal(isValidNewPlaybookName('ü.yml'), false, 'non-ASCII is rejected');
});

test('normalize then validate agrees on the accepted filename shape', () => {
  assert.equal(isValidNewPlaybookName(normalizeNewPlaybookName('valid-name')), true);
  assert.equal(isValidNewPlaybookName(normalizeNewPlaybookName('valid.yaml')), true);
  assert.equal(isValidNewPlaybookName(normalizeNewPlaybookName('a b')), false);
  assert.equal(isValidNewPlaybookName(normalizeNewPlaybookName('..')), false);
  assert.equal(isValidNewPlaybookName(normalizeNewPlaybookName('.hidden')), false);
  assert.equal(isValidNewPlaybookName(normalizeNewPlaybookName('   ')), false);
});
