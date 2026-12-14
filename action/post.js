// Post step of the Tossbox action: delete the device (runs always, also
// when the job failed or was cancelled).
'use strict';

const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');
const lib = require('./lib');

function main() {
  const id = lib.getState('device_id');
  const tb = lib.getState('tb');
  const config = lib.getState('config');
  if (!id || !tb) return;
  if (!lib.boolInput('cleanup', true)) {
    console.log(`Keeping device ${id} (cleanup: false); it is deleted when its ttl ends.`);
    return;
  }
  const env = { ...process.env, TOSSBOX_URL: lib.getInput('url'), TOSSBOX_TOKEN: lib.getInput('token'), TOSSBOX_CONFIG: config };
  const r = spawnSync(tb, ['rm', id, '--yes', '--ignore-missing'], { env, stdio: 'inherit' });
  if (r.error || r.status !== 0) {
    lib.command('warning', `could not delete Tossbox device ${id} (${r.error ? r.error.message : `exit ${r.status}`}); it is deleted when its ttl ends`);
  }
  if (config) fs.rmSync(path.dirname(config), { recursive: true, force: true });
}

try {
  main();
} catch (err) {
  lib.command('warning', `cleanup failed: ${err.message}`);
}
