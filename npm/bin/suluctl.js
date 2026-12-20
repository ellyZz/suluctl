#!/usr/bin/env node
// Runs the suluctl binary for this platform. On first use it downloads the
// release archive from GitHub, checks it against the SHA-256 pinned in this
// package, and keeps the binary in the user's cache. No install script runs.
'use strict';

const { spawn, spawnSync } = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const { version } = require('../package.json');
const checksums = require('../checksums.json');

const OS = { darwin: 'darwin', linux: 'linux', win32: 'windows' }[process.platform];
const ARCH = { x64: 'amd64', arm64: 'arm64' }[process.arch];

function fail(message) {
  console.error(`suluctl: ${message}`);
  process.exit(1);
}

function cacheDir() {
  const base = process.env.SULUCTL_CACHE
    || (process.platform === 'win32' && process.env.LOCALAPPDATA)
    || process.env.XDG_CACHE_HOME
    || path.join(os.homedir(), '.cache');
  return path.join(base, 'suluctl', version);
}

async function ensureBinary() {
  const archive = `suluctl_${version}_${OS}_${ARCH}.${OS === 'windows' ? 'zip' : 'tar.gz'}`;
  const expected = checksums[archive];
  if (!OS || !ARCH || !expected) {
    fail(`no build for ${process.platform}/${process.arch}. See https://github.com/ellyZz/suluctl/releases`);
  }
  const dir = cacheDir();
  const binary = path.join(dir, OS === 'windows' ? 'suluctl.exe' : 'suluctl');
  if (fs.existsSync(binary)) return binary;

  const url = `https://github.com/ellyZz/suluctl/releases/download/v${version}/${archive}`;
  process.stderr.write(`suluctl: downloading ${archive} (first run only)\n`);
  const response = await fetch(url).catch((e) => fail(`cannot download ${url}: ${e.message}`));
  if (!response.ok) fail(`cannot download ${url}: HTTP ${response.status}`);
  const data = Buffer.from(await response.arrayBuffer());
  const actual = crypto.createHash('sha256').update(data).digest('hex');
  if (actual !== expected) {
    fail(`${archive} does not match its checksum; nothing was installed.\n  expected ${expected}\n  got      ${actual}`);
  }

  // Unpack beside the final place and rename, so a second process never sees half a binary.
  const staging = fs.mkdtempSync(path.join(os.tmpdir(), 'suluctl-'));
  const file = path.join(staging, archive);
  fs.writeFileSync(file, data);
  // On Windows a bare name is looked up in the current directory first, and the
  // current directory is whatever repository the user is in: name tar by its full path.
  const tar = process.platform === 'win32'
    ? path.join(process.env.SystemRoot || 'C:\\Windows', 'System32', 'tar.exe')
    : 'tar';
  const unpacked = spawnSync(tar, ['-xf', file, '-C', staging], { stdio: 'inherit', cwd: staging });
  if (unpacked.status !== 0) fail(`cannot unpack ${archive}: is "tar" installed?`);
  fs.mkdirSync(dir, { recursive: true });
  const fresh = path.join(staging, path.basename(binary));
  fs.chmodSync(fresh, 0o755);
  try {
    fs.renameSync(fresh, binary);
  } catch {
    fs.copyFileSync(fresh, binary); // the cache is on another volume than the temp directory
    fs.chmodSync(binary, 0o755);
  }
  fs.rmSync(staging, { recursive: true, force: true });
  return binary;
}

ensureBinary().then((binary) => {
  const child = spawn(binary, process.argv.slice(2), { stdio: 'inherit' });
  // Ctrl-C reaches the child through the terminal; keep this process alive to report its exit code.
  for (const signal of ['SIGINT', 'SIGTERM']) process.on(signal, () => child.kill(signal));
  child.on('error', (e) => fail(`cannot run ${binary}: ${e.message}`));
  child.on('exit', (code, signal) => process.exit(signal ? 1 : code ?? 1));
});
