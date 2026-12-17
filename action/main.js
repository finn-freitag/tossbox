// Main step of the Tossbox action: install tb, create the device, wait for
// it and publish its connection details as outputs.
'use strict';

const crypto = require('crypto');
const os = require('os');
const path = require('path');
const lib = require('./lib');

async function main() {
  const url = lib.requiredInput('url');
  const token = lib.requiredInput('token');
  lib.mask(token);
  const inputs = {
    template: lib.requiredInput('template'),
    name: lib.getInput('name'),
    ttl: lib.getInput('ttl', '2h'),
    vcpus: lib.getInput('vcpus'),
    ram: lib.getInput('ram'),
    disk: lib.getInput('disk'),
    node: lib.getInput('node'),
    network: lib.getInput('network'),
    services: lib.getInput('services'),
    params: lib.getInput('params'),
  };
  const wait = lib.boolInput('wait', true);
  const timeout = lib.getInput('timeout', '20m');
  const args = lib.createArgs(inputs);

  const tb = await lib.installTb();
  lib.setOutput('tb-path', tb);
  lib.addPath(path.dirname(tb));
  lib.saveState('tb', tb);

  // A config file of its own: tb remembers the created device there, so
  // later steps can run "tb ssh" without naming it.
  const config = path.join(process.env.RUNNER_TEMP || os.tmpdir(), `tossbox-${crypto.randomUUID()}`, 'config.json');
  lib.saveState('config', config);
  const env = { ...process.env, TOSSBOX_URL: url, TOSSBOX_TOKEN: token, TOSSBOX_CONFIG: config };
  // The token only goes to later steps if asked for (export-env: true).
  for (const [k, v] of Object.entries(lib.envExports({ url, token, config, exportToken: lib.boolInput('export-env', false) }))) {
    lib.exportVariable(k, v);
  }

  const id = lib.runTb(tb, args, env).trim();
  if (!id) throw new Error('tb create printed no device ID');
  // Saved before waiting, so the post step deletes the device even if
  // waiting fails.
  lib.saveState('device_id', id);
  console.log(`Created device ${id}`);

  const json = lib.runTb(tb, wait ? ['wait', id, '--json', '--timeout', timeout] : ['show', id, '--json'], env);
  const device = JSON.parse(json);
  const out = lib.deviceOutputs(device);
  lib.mask(out.password);
  for (const [k, v] of Object.entries(out)) lib.setOutput(k, v);
  lib.setOutput('device-json', JSON.stringify(device));
  console.log(`Device ${out.name} (${out.host}) is ${wait ? 'ready' : 'created'}${out['ssh-command'] ? `: ${out['ssh-command']}` : ''}`);
}

main().catch((err) => {
  lib.command('error', err.message);
  process.exitCode = 1;
});
