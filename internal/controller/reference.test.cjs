const { test } = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');

const sourcePath = path.join(__dirname, 'reference.js');
const source = fs.readFileSync(sourcePath, 'utf8');

function fixture({ rejectCopy = false } = {}) {
  const copied = [];
  const makeElement = () => ({
    attributes: {}, children: [], textContent: '',
    setAttribute(name, value) { this.attributes[name] = value; },
    getAttribute(name) { return this.attributes[name]; },
    append(...children) { this.children.push(...children); },
    prepend(...children) { this.children.unshift(...children); },
    addEventListener(name, handler) { this[name] = handler; },
  });
  const sidebar = makeElement();
  const controls = makeElement();
  const code = { textContent: 'curl example' };
  const picker = { parentElement: { parentElement: controls } };
  const card = {
    querySelector(selector) {
      if (selector === '[data-testid="client-picker"]') return picker;
      if (selector === '.request-editor-section pre code') return code;
      return null;
    },
  };
  controls.querySelector = (selector) => controls.children.find((item) => selector === '.reference-request-copy' && item.className === 'reference-request-copy');
  sidebar.querySelector = (selector) => sidebar.children.find((item) => selector === '.reference-brand' && item.className === 'reference-brand');
  const block = makeElement();
  block.querySelector = (selector) => selector === 'code' ? code : block.children.find((item) => item.className === 'reference-copy');
  const link = makeElement();
  link.attributes.href = '#tag/payments/POST/v1/payments';
  link.querySelector = () => link.children.find((item) => item.className === 'reference-endpoint-summary');
  const document = {
    baseURI: 'https://example.test/docs', body: {}, createElement: makeElement,
    querySelector(selector) { return selector === '.t-doc__sidebar' ? sidebar : null; },
    querySelectorAll(selector) {
      if (selector === '.request-card') return [card];
      if (selector === '.endpoints-card a.endpoint') return [link];
      return [block];
    },
  };
  let observer;
  const context = {
    document, URL, console,
    MutationObserver: class { constructor(callback) { observer = callback; } observe() {} },
    navigator: { clipboard: { async writeText(text) { if (rejectCopy) throw new Error('clipboard denied'); copied.push(text); } } },
    window: { setTimeout(callback) { callback(); } },
    fetch: async () => ({ ok: true, json: async () => ({ paths: { '/v1/payments': { post: { summary: 'Create payment' } } } }) }),
  };
  vm.runInNewContext(source, context, { filename: sourcePath });
  return { sidebar, controls, block, link, copied, refresh: () => observer() };
}

test('adds reference controls once and copies the displayed request', async () => {
  const f = fixture();
  await new Promise(setImmediate);
  assert.equal(f.sidebar.children[0].className, 'reference-brand');
  assert.equal(f.link.attributes['aria-label'], 'Create payment, POST /v1/payments');
  assert.equal(f.link.children[0].textContent, 'Create payment');
  f.refresh();
  assert.equal(f.controls.children.length, 1);
  assert.equal(f.block.children.length, 1);
  await f.controls.children[0].click();
  await f.block.children[0].click();
  assert.deepEqual(f.copied, ['curl example', 'curl example']);
  assert.equal(f.controls.children[0].textContent, 'Copy');
});

test('handles clipboard errors without an unhandled rejection', async () => {
  const f = fixture({ rejectCopy: true });
  await f.controls.children[0].click();
  await f.block.children[0].click();
  assert.equal(f.controls.children[0].textContent, 'Copy');
  assert.deepEqual(f.copied, []);
});
