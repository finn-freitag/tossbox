// Unit tests for the action helpers: node --test action/
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const os = require('os');
const path = require('path');
const lib = require('./lib');

test('releaseVersion', () => {
  assert.strictEqual(lib.releaseVersion('', 'v1.2.3'), 'v1.2.3');
  assert.strictEqual(lib.releaseVersion('', 'main'), 'latest');
  assert.strictEqual(lib.releaseVersion('', ''), 'latest');
  assert.strictEqual(lib.releaseVersion('source', 'v1.2.3'), 'source');
});

test('checksumFor', () => {
  const h = 'a'.repeat(64);
  const sums = `${'b'.repeat(64)}  tb-linux-arm64\n${h}  tb-linux-amd64\n`;
  assert.strictEqual(lib.checksumFor(sums, 'tb-linux-amd64'), h);
  assert.strictEqual(lib.checksumFor(sums, 'tb-darwin-amd64'), '');
});

test('createArgs', () => {
  const args = lib.createArgs({ template: 'debian-13', ttl: '1h', ram: '4G', services: 'ssh,http', params: 'a=1\n\n b=2 \n' });
  assert.deepStrictEqual(args, ['create', 'debian-13', '--quiet', '--ttl', '1h', '--ram', '4G', '--service', 'ssh,http', '--param', 'a=1', '--param', 'b=2']);
  assert.throws(() => lib.createArgs({ template: 't', ttl: '1h', params: 'novalue' }));
});

test('deviceOutputs', () => {
  const out = lib.deviceOutputs({
    id: 'id1', name: 'box', hostname: 'box', fqdn: 'box.example.com',
    services: [
      { name: 'http', port: 40002, connect: 'http://box.example.com' },
      { name: 'ssh', port: 40000, username: 'tossbox', password: 'pw', connect: 'ssh -p 40000 tossbox@100.64.0.1' },
    ],
  });
  assert.deepStrictEqual(out, {
    'device-id': 'id1', name: 'box', hostname: 'box', host: '100.64.0.1', 'ssh-port': '40000',
    'ssh-command': 'ssh -p 40000 tossbox@100.64.0.1', user: 'tossbox', password: 'pw',
  });
  assert.strictEqual(lib.deviceOutputs({ id: 'x', fqdn: 'f', services: [] })['ssh-port'], '');
});

test('setOutput uses a heredoc delimiter', () => {
  const file = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'tbact-')), 'out');
  fs.writeFileSync(file, '');
  process.env.GITHUB_OUTPUT = file;
  lib.setOutput('password', 'a\nb=c');
  const text = fs.readFileSync(file, 'utf8');
  assert.match(text, /^password<<(ghadelimiter_[0-9a-f-]+)\na\nb=c\n\1\n$/);
});

test('inputs', () => {
  process.env['INPUT_TB-VERSION'] = ' v1.0.0 ';
  process.env.INPUT_WAIT = 'false';
  assert.strictEqual(lib.getInput('tb-version'), 'v1.0.0');
  assert.strictEqual(lib.boolInput('wait', true), false);
  assert.strictEqual(lib.boolInput('cleanup', true), true);
  process.env.INPUT_WAIT = 'maybe';
  assert.throws(() => lib.boolInput('wait', true));
});

test('envExports only includes the token on request', () => {
  const a = { url: 'https://t.example', token: 'tbt_secret', config: '/tmp/c.json' };
  assert.deepStrictEqual(lib.envExports({ ...a, exportToken: false }), { TOSSBOX_URL: a.url, TOSSBOX_CONFIG: a.config });
  assert.deepStrictEqual(lib.envExports({ ...a, exportToken: true }), { TOSSBOX_URL: a.url, TOSSBOX_CONFIG: a.config, TOSSBOX_TOKEN: a.token });
});
