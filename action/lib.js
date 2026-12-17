// Helpers for the Tossbox GitHub Action. Only Node.js built-ins, so the
// action needs no npm install and no bundled dependencies.
'use strict';

const crypto = require('crypto');
const fs = require('fs');
const https = require('https');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');

function getInput(name, def = '') {
  const v = process.env[`INPUT_${name.replace(/ /g, '_').toUpperCase()}`];
  return v === undefined || v.trim() === '' ? def : v.trim();
}

function requiredInput(name) {
  const v = getInput(name);
  if (!v) throw new Error(`input "${name}" is required`);
  return v;
}

function boolInput(name, def) {
  const v = getInput(name, String(def)).toLowerCase();
  if (['true', 'yes', '1', 'on'].includes(v)) return true;
  if (['false', 'no', '0', 'off'].includes(v)) return false;
  throw new Error(`input "${name}" must be true or false, not "${v}"`);
}

// Escaping of workflow command data (see @actions/core).
function escapeData(s) {
  return String(s).replace(/%/g, '%25').replace(/\r/g, '%0D').replace(/\n/g, '%0A');
}

function command(cmd, msg) {
  process.stdout.write(`::${cmd}::${escapeData(msg)}${os.EOL}`);
}

function mask(secret) {
  if (secret) command('add-mask', secret);
}

// appendFileCommand writes name=value to a GITHUB_* file with a random
// heredoc delimiter, so values can't inject further entries.
function appendFileCommand(envVar, name, value) {
  const file = process.env[envVar];
  if (!file) throw new Error(`${envVar} is not set (not running in GitHub Actions?)`);
  const delim = `ghadelimiter_${crypto.randomUUID()}`;
  value = String(value);
  if (name.includes(delim) || value.includes(delim)) throw new Error('unexpected delimiter in value');
  fs.appendFileSync(file, `${name}<<${delim}${os.EOL}${value}${os.EOL}${delim}${os.EOL}`, { encoding: 'utf8' });
}

const setOutput = (name, value) => appendFileCommand('GITHUB_OUTPUT', name, value);
const saveState = (name, value) => appendFileCommand('GITHUB_STATE', name, value);
const exportVariable = (name, value) => {
  appendFileCommand('GITHUB_ENV', name, value);
  process.env[name] = value;
};
const getState = (name) => process.env[`STATE_${name}`] || '';

function addPath(dir) {
  const file = process.env.GITHUB_PATH;
  if (file) fs.appendFileSync(file, dir + os.EOL, { encoding: 'utf8' });
  process.env.PATH = `${dir}${path.delimiter}${process.env.PATH}`;
}

function platform() {
  const goos = { linux: 'linux', darwin: 'darwin', win32: 'windows' }[process.platform];
  const goarch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
  if (!goos || !goarch) throw new Error(`no tb build for ${process.platform}/${process.arch}`);
  return { goos, goarch, exe: goos === 'windows' ? '.exe' : '' };
}

// get downloads url (following redirects) into memory.
function get(url, redirects = 10) {
  return new Promise((resolve, reject) => {
    const req = https.get(url, { headers: { 'User-Agent': 'tossbox-action' } }, (res) => {
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
        res.resume();
        if (redirects <= 0) return reject(new Error(`too many redirects for ${url}`));
        return resolve(get(new URL(res.headers.location, url).toString(), redirects - 1));
      }
      if (res.statusCode !== 200) {
        res.resume();
        return reject(new Error(`GET ${url}: HTTP ${res.statusCode}`));
      }
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => resolve(Buffer.concat(chunks)));
      res.on('error', reject);
    });
    req.setTimeout(120000, () => req.destroy(new Error(`timeout downloading ${url}`)));
    req.on('error', reject);
  });
}

// checksumFor finds the hash of asset in a SHA256SUMS file.
function checksumFor(sums, asset) {
  for (const line of sums.split(/\r?\n/)) {
    const m = line.trim().match(/^([0-9a-f]{64})\s+\*?(.+)$/i);
    if (m && m[2] === asset) return m[1].toLowerCase();
  }
  return '';
}

// releaseVersion picks the release to download: the input, else the action's
// own tag (uses: ...@v1.2.3), else latest.
function releaseVersion(input, actionRef) {
  if (input) return input;
  if (/^v\d+\.\d+\.\d+/.test(actionRef || '')) return actionRef;
  return 'latest';
}

async function download(repo, version, dest) {
  const { goos, goarch, exe } = platform();
  const asset = `tb-${goos}-${goarch}${exe}`;
  const base = version === 'latest'
    ? `https://github.com/${repo}/releases/latest/download`
    : `https://github.com/${repo}/releases/download/${encodeURIComponent(version)}`;
  const [bin, sums] = await Promise.all([get(`${base}/${asset}`), get(`${base}/SHA256SUMS`)]);
  const want = checksumFor(sums.toString('utf8'), asset);
  const got = crypto.createHash('sha256').update(bin).digest('hex');
  if (!want) throw new Error(`${asset} is not listed in SHA256SUMS of ${version}`);
  if (want !== got) throw new Error(`checksum mismatch for ${asset}: ${got} != ${want}`);
  fs.mkdirSync(path.dirname(dest), { recursive: true });
  fs.writeFileSync(dest, bin, { mode: 0o755 });
}

// buildFromSource builds cmd/tb from the action's checkout (the whole repo is
// checked out at the action's ref) with the Go toolchain on the runner.
function buildFromSource(dest, version) {
  const root = path.resolve(__dirname, '..');
  if (!fs.existsSync(path.join(root, 'go.mod')) || !fs.existsSync(path.join(root, 'cmd', 'tb'))) {
    throw new Error(`no tb source next to the action (${root})`);
  }
  const ldflags = `-s -w -X github.com/finn-freitag/tossbox/internal/version.Version=${version || 'source'}`;
  const r = spawnSync('go', ['build', '-trimpath', '-ldflags', ldflags, '-o', dest, './cmd/tb'], {
    cwd: root, stdio: 'inherit', env: { ...process.env, CGO_ENABLED: '0' },
  });
  if (r.error && r.error.code === 'ENOENT') {
    throw new Error('Go is not installed; add actions/setup-go before this action or use a tb release (tb-version)');
  }
  if (r.status !== 0) throw new Error(`go build failed (exit ${r.status})`);
}

// installTb returns the path of a usable tb binary.
async function installTb() {
  const given = getInput('tb-path');
  if (given) return path.resolve(given);
  const { goos, goarch, exe } = platform();
  const repo = process.env.GITHUB_ACTION_REPOSITORY || 'finn-freitag/tossbox';
  const actionRef = process.env.GITHUB_ACTION_REF || '';
  const version = releaseVersion(getInput('tb-version'), actionRef);
  const cache = process.env.RUNNER_TOOL_CACHE || process.env.RUNNER_TEMP || os.tmpdir();
  const dir = path.join(cache, 'tossbox-tb', version.replace(/[^A-Za-z0-9._-]/g, '_'), `${goos}-${goarch}`);
  const dest = path.join(dir, `tb${exe}`);
  if (version === 'source') {
    buildFromSource(dest, actionRef);
    return dest;
  }
  if (version !== 'latest' && fs.existsSync(dest)) return dest;
  try {
    await download(repo, version, dest);
    return dest;
  } catch (err) {
    command('warning', `downloading tb ${version} failed (${err.message}); building it from source`);
    buildFromSource(dest, actionRef || version);
    return dest;
  }
}

// runTb runs tb and returns its stdout; stderr (progress, errors) goes to the log.
function runTb(tb, args, env) {
  const r = spawnSync(tb, args, { env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'], maxBuffer: 64 << 20 });
  if (r.error) throw r.error;
  if (r.status !== 0) {
    const err = new Error(`tb ${args[0]} failed with exit code ${r.status}`);
    err.exitCode = r.status;
    throw err;
  }
  return r.stdout;
}

// createArgs builds the tb create arguments from the inputs.
function createArgs(inputs) {
  const args = ['create', inputs.template, '--quiet', '--ttl', inputs.ttl];
  const flags = { name: '--name', vcpus: '--vcpus', ram: '--ram', disk: '--disk', node: '--node', network: '--network', services: '--service' };
  for (const [k, flag] of Object.entries(flags)) {
    if (inputs[k]) args.push(flag, inputs[k]);
  }
  for (const line of (inputs.params || '').split(/\r?\n/)) {
    const p = line.trim();
    if (!p) continue;
    if (!p.includes('=')) throw new Error(`params: "${p}" is not key=value`);
    args.push('--param', p);
  }
  return args;
}

// deviceOutputs extracts the action outputs from a device object.
function deviceOutputs(d) {
  const ssh = (d.services || []).find((s) => s.name === 'ssh');
  const cred = (d.services || []).find((s) => s.username) || {};
  let host = d.fqdn || '';
  if (ssh && ssh.connect) {
    const m = ssh.connect.match(/@([^\s@]+)$/);
    if (m) host = m[1];
  }
  return {
    'device-id': d.id,
    name: d.name,
    hostname: d.hostname,
    host,
    'ssh-port': ssh ? String(ssh.port) : '',
    'ssh-command': ssh ? ssh.connect : '',
    user: cred.username || '',
    password: cred.password || '',
  };
}

// envExports lists the variables the main step exports to later steps. The
// API token is only included on request (exportToken): every later step,
// including third-party actions, could read it from the environment.
function envExports({ url, token, config, exportToken }) {
  const out = { TOSSBOX_URL: url, TOSSBOX_CONFIG: config };
  if (exportToken) out.TOSSBOX_TOKEN = token;
  return out;
}

module.exports = {
  envExports,
  getInput, requiredInput, boolInput, command, mask, setOutput, saveState, getState, exportVariable, addPath,
  platform, checksumFor, releaseVersion, installTb, runTb, createArgs, deviceOutputs, escapeData,
};
