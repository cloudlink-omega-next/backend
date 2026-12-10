// Builds the deployable artifact in dist/:
//   dist/backend    - the Go server binary (the app itself)
//   dist/server.mjs - the Node wrapper that bridges the Composer service node to it
//   dist/service.mjs- the service declaration, imported by the wrapper at runtime
//
// The Go toolchain is downloaded into .cache/ when the build machine does not
// already have one, so the build is self-contained.

import { accessSync, constants, mkdirSync, copyFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { spawnSync } from 'node:child_process';
import { x as untar } from 'tar';

const root = fileURLToPath(new URL('..', import.meta.url));
const cacheDir = new URL('.cache/', new URL(`file://${root}`));
const distDir = new URL('dist/', new URL(`file://${root}`));

const GO_VERSION = '1.24.1';

function goArch() {
  switch (process.arch) {
    case 'x64': return 'amd64';
    case 'arm64': return 'arm64';
    default: throw new Error(`Unsupported architecture: ${process.arch}`);
  }
}

function goOs() {
  switch (process.platform) {
    case 'linux': return 'linux';
    case 'darwin': return 'darwin';
    default: throw new Error(`Unsupported platform: ${process.platform}`);
  }
}

async function ensureGo() {
  const goBin = new URL('go/bin/go', cacheDir);
  try {
    accessSync(goBin, constants.X_OK);
    return fileURLToPath(goBin);
  } catch {
    // not downloaded yet
  }

  const tarball = `go${GO_VERSION}.${goOs()}-${goArch()}.tar.gz`;
  const url = `https://go.dev/dl/${tarball}`;
  console.log(`Downloading Go toolchain: ${url}`);
  const response = await fetch(url);
  if (!response.ok) {
    throw new Error(`Failed to download ${url}: ${response.status}`);
  }
  mkdirSync(cacheDir, { recursive: true });
  const tarballPath = new URL(tarball, cacheDir);
  const { writeFileSync } = await import('node:fs');
  writeFileSync(tarballPath, Buffer.from(await response.arrayBuffer()));

  console.log('Extracting Go toolchain...');
  await untar({ file: fileURLToPath(tarballPath), cwd: fileURLToPath(cacheDir) });
  accessSync(goBin, constants.X_OK);
  return fileURLToPath(goBin);
}

function run(cmd, args, env) {
  const result = spawnSync(cmd, args, { stdio: 'inherit', env, cwd: root });
  if (result.status !== 0) {
    throw new Error(`${cmd} ${args.join(' ')} exited with ${result.status}`);
  }
}

const go = await ensureGo();
mkdirSync(distDir, { recursive: true });

run(go, ['build', '-trimpath', '-o', 'dist/backend', '.'], {
  ...process.env,
  CGO_ENABLED: '0',
  GOPATH: new URL('gopath/', cacheDir).pathname,
  GOMODCACHE: new URL('gomodcache/', cacheDir).pathname,
  GOCACHE: new URL('gocache/', cacheDir).pathname,
});

// The service declaration and the wrapper must ship inside the build output.
copyFileSync(new URL('service.mjs', new URL(`file://${root}`)), new URL('service.mjs', distDir));
copyFileSync(new URL('server.mjs', new URL(`file://${root}`)), new URL('server.mjs', distDir));

console.log('Build complete: dist/backend, dist/server.mjs, dist/service.mjs');
