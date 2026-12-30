import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { cpSync, chmodSync, lstatSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, readlinkSync, renameSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { dirname, join, posix, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

import { verifySnapshot, verifyTermuxInRelease } from './fetch-termux-sources.mjs';
import { verifyRootfsSnapshot } from './fetch-debian-rootfs.mjs';
import { verifyDebianAptDirectory } from './fetch-debian-apt.mjs';
import { installRuntimeProfile } from './install-debian-packages.mjs';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');
const TERMUX_LOCK_PATH = join(ROOT, 'packaging/proot/termux-packages.lock.json');
const DEBIAN_LOCK_PATH = join(ROOT, 'packaging/proot/debian-rootfs.lock.json');
const MAX_ARCHIVE_LIST = 2 * 1024 * 1024;
const MAX_DEB_DATA = 8 * 1024 * 1024;
const ARCHITECTURES = new Set(['aarch64', 'arm']);

function command(name, args, options = {}) {
  const result = spawnSync(name, args, {
    ...options,
    encoding: options.encoding ?? null,
    maxBuffer: options.maxBuffer ?? MAX_ARCHIVE_LIST,
  });
  if (result.error) throw result.error;
  if (result.status !== 0) {
    const stderr = Buffer.isBuffer(result.stderr) ? result.stderr.toString('utf8') : (result.stderr ?? '');
    throw new Error(`${name} failed (${result.status}): ${stderr.trim()}`);
  }
  return result.stdout;
}

function regularFile(path, label) {
  const info = lstatSync(path);
  assert.ok(info.isFile() && !info.isSymbolicLink(), `${label} must be a regular file`);
  return info;
}

function inputFile(directory, name, label = name) {
  const path = join(directory, name);
  regularFile(path, label);
  return readFileSync(path);
}

function inputDirectory(path, label) {
  const info = lstatSync(path);
  assert.ok(info.isDirectory() && !info.isSymbolicLink(), `${label} must be a real directory`);
}

function ensureAbsent(path) {
  try {
    lstatSync(path);
    throw new Error(`Output directory already exists: ${path}`);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }
}

function validateArchiveEntries(entries, label) {
  for (const rawName of entries) {
    const name = rawName.replace(/\/$/, '');
    if (!name || name === '.') continue;
    if (name.includes('\0') || name.startsWith('/')) {
      throw new Error(`Unsafe ${label} archive path: ${rawName}`);
    }
    const normalized = posix.normalize(name);
    if (normalized === '..' || normalized.startsWith('../')) {
      throw new Error(`Unsafe ${label} archive path: ${rawName}`);
    }
  }
}

function listTarFile(path, compression, label) {
  const args = ['--list', '--file', path];
  if (compression) args.splice(1, 0, compression);
  const output = command('tar', args, { maxBuffer: MAX_ARCHIVE_LIST });
  const entries = output.toString('utf8').split('\n').filter(Boolean);
  validateArchiveEntries(entries, label);
  return entries;
}

function rootfsHardLinks(path) {
  const output = command('tar', ['--list', '--verbose', '--quoting-style=escape', '--file', path]);
  const links = [];
  for (const line of output.toString('utf8').split('\n')) {
    if (!line.startsWith('h')) continue;
    const match = /^h\S*\s+\S+\s+\d+\s+\d{4}-\d\d-\d\d\s+\d\d:\d\d\s+(.+?) link to (.+)$/.exec(line);
    assert.ok(match, `Cannot parse Debian hard-link entry: ${line}`);
    const decode = value => value.replace(/\\([0-7]{3})/g, (_, octal) => String.fromCharCode(Number.parseInt(octal, 8)))
      .replace(/\\(.)/g, '$1');
    const name = decode(match[1]);
    const target = decode(match[2]);
    validateArchiveEntries([name, target], 'Debian rootfs');
    links.push({ name: posix.normalize(name), target: posix.normalize(target) });
  }
  return links;
}

function listTarBytes(data, compression, label) {
  const args = ['--list', '--file', '-'];
  if (compression) args.splice(1, 0, compression);
  const output = command('tar', args, { input: data, maxBuffer: MAX_ARCHIVE_LIST });
  const entries = output.toString('utf8').split('\n').filter(Boolean);
  validateArchiveEntries(entries, label);
  return entries;
}

function extractTarFile(path, destination, compression, label, excludes = []) {
  listTarFile(path, compression, label);
  const args = [
    '--extract', '--file', path, '--directory', destination,
    '--no-same-owner', '--same-permissions', '--numeric-owner', '--keep-directory-symlink', '--no-wildcards',
    ...excludes.flatMap(name => ['--exclude', name]),
  ];
  if (compression) args.splice(1, 0, compression);
  command('tar', args, { maxBuffer: MAX_ARCHIVE_LIST });
}

function extractRootfsLayer(path, destination, label) {
  const links = rootfsHardLinks(path);
  extractTarFile(path, destination, '--gzip', label, links.map(link => link.name));
  for (const link of links) {
    const source = join(destination, link.target);
    const target = join(destination, link.name);
    const sourceInfo = lstatSync(source);
    assert.ok(sourceInfo.isFile() && !sourceInfo.isSymbolicLink(), `Debian hard-link source is not a regular file: ${link.target}`);
    ensureAbsent(target);
    cpSync(source, target, { preserveTimestamps: true });
    chmodSync(target, sourceInfo.mode & 0o777);
  }
}

// OCI image layer merge semantics. A file named `.wh.<name>` deletes the
// sibling entry <name>; `.wh..wh..opq` makes its directory opaque, dropping
// everything the merge base had inside it before the layer applies. Legacy
// char-device 0:0 whiteouts are not read here because OCI tarballs, which is
// what the locked Debian snapshots contain, only use the .wh. file form.
const whiteoutPrefix = '.wh.';
const opaqueDirectoryMarker = '.wh..wh..opq';

export function planLayerWhiteouts(entries) {
  const clearDirectories = [];
  const removePaths = [];
  for (const raw of entries) {
    const name = raw.replace(/\/$/, '');
    const directory = posix.dirname(name);
    const base = posix.basename(name);
    if (base === opaqueDirectoryMarker) {
      if (directory !== '.') clearDirectories.push(directory);
      continue;
    }
    if (!base.startsWith(whiteoutPrefix) || base.length === whiteoutPrefix.length) continue;
    const victim = base.slice(whiteoutPrefix.length);
    removePaths.push(directory === '.' ? victim : posix.join(directory, victim));
  }
  return { clearDirectories, removePaths };
}

// Applied before extracting the layer so the layer's own files win, matching
// containerd/OCI mount ordering. Entries are already safety-normalized.
export function applyLayerWhiteouts(rootfs, entries) {
  const { clearDirectories, removePaths } = planLayerWhiteouts(entries);
  for (const directory of clearDirectories) {
    const path = join(rootfs, directory);
    let children;
    try {
      children = readdirSync(path);
    } catch (error) {
      if (error.code === 'ENOENT' || error.code === 'ENOTDIR') continue;
      throw error;
    }
    for (const child of children) rmSync(join(path, child), { recursive: true, force: true });
  }
  for (const victim of removePaths) rmSync(join(rootfs, victim), { recursive: true, force: true });
}

// tar materializes the markers as plain files; they must never survive into
// the merged rootfs, even on the first layer.
export function stripLayerWhiteoutMarkers(rootfs, entries) {
  for (const raw of entries) {
    const name = raw.replace(/\/$/, '');
    const base = posix.basename(name);
    if (base !== opaqueDirectoryMarker && !(base.startsWith(whiteoutPrefix) && base.length > whiteoutPrefix.length)) continue;
    rmSync(join(rootfs, name), { recursive: true, force: true });
  }
}

function extractTarBytes(data, destination, compression, label) {
  listTarBytes(data, compression, label);
  const args = [
    '--extract', '--file', '-', '--directory', destination,
    '--no-same-owner', '--same-permissions', '--numeric-owner', '--keep-directory-symlink',
  ];
  if (compression) args.splice(1, 0, compression);
  command('tar', args, { input: data, maxBuffer: MAX_ARCHIVE_LIST });
}

function debDataArchive(path) {
  return command('ar', ['p', path, 'data.tar.xz'], { maxBuffer: MAX_DEB_DATA });
}

function extractDeb(path, destination, packageName) {
  const data = debDataArchive(path);
  extractTarBytes(data, destination, '--xz', `Termux ${packageName}`);
}

function rootfsDirectory(rootfs, parts) {
  let current = rootfs;
  for (const part of parts) {
    current = join(current, part);
    try {
      const info = lstatSync(current);
      assert.ok(info.isDirectory() && !info.isSymbolicLink(), `Rootfs path must be a real directory: ${current}`);
    } catch (error) {
      if (error.code !== 'ENOENT') throw error;
      mkdirSync(current, { mode: 0o755 });
    }
  }
  return current;
}

function addCertificateBundle(rootfs, bundle) {
  const etcSSL = rootfsDirectory(rootfs, ['etc', 'ssl']);
  const certDirectory = rootfsDirectory(rootfs, ['etc', 'ssl', 'certs']);
  writeFileSync(join(certDirectory, 'ca-certificates.crt'), bundle, { flag: 'wx', mode: 0o644 });
  symlinkSync('certs/ca-certificates.crt', join(etcSSL, 'cert.pem'));

  const usrSSL = rootfsDirectory(rootfs, ['usr', 'lib', 'ssl']);
  symlinkSync('/etc/ssl/certs/ca-certificates.crt', join(usrSSL, 'cert.pem'));
  symlinkSync('/etc/ssl/certs', join(usrSSL, 'certs'));
}

function pinAptSources(rootfs, snapshot) {
  const directory = rootfsDirectory(rootfs, ['etc', 'apt', 'sources.list.d']);
  const path = join(directory, 'debian.sources');
  const info = lstatSync(path);
  assert.ok(info.isFile() && !info.isSymbolicLink(), 'Debian APT source file must be a regular file');
  const source = [
    'Types: deb',
    `URIs: https://snapshot.debian.org/archive/debian/${snapshot}`,
    'Suites: trixie',
    'Components: main',
    'Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp',
    'Check-Valid-Until: no',
    '',
  ].join('\n');
  writeFileSync(path, source, { mode: info.mode & 0o777 });
}

function expectedELF(path, architecture, label) {
  const bytes = readFileSync(path);
  assert.ok(bytes.length >= 20 && bytes.subarray(0, 4).equals(Buffer.from([0x7f, 0x45, 0x4c, 0x46])), `${label} is not an ELF file`);
  const expectedClass = architecture === 'aarch64' ? 2 : 1;
  const expectedMachine = architecture === 'aarch64' ? 183 : 40;
  assert.equal(bytes[4], expectedClass, `${label} ELF class does not match ${architecture}`);
  assert.equal(bytes[5], 1, `${label} ELF must be little-endian`);
  assert.equal(bytes.readUInt16LE(18), expectedMachine, `${label} ELF machine does not match ${architecture}`);
}

function executable(path, architecture, label) {
  const info = regularFile(path, label);
  assert.ok((info.mode & 0o111) !== 0 && (info.mode & 0o022) === 0, `${label} must be a non-writable executable`);
  expectedELF(path, architecture, label);
}

function copyRegular(source, destination, architecture, label) {
  executable(source, architecture, label);
  cpSync(source, destination, { preserveTimestamps: true });
  chmodSync(destination, lstatSync(source).mode & 0o777);
}

function copySymlink(source, destination, target, label) {
  const info = lstatSync(source);
  assert.ok(info.isSymbolicLink(), `${label} must be a symbolic link`);
  assert.equal(readlinkSync(source), target, `${label} link target changed`);
  symlinkSync(target, destination);
}

function copyLibrary(sourceRoot, destinationRoot, relative, label) {
  const source = join(sourceRoot, 'lib', relative);
  const destination = join(destinationRoot, relative);
  mkdirSync(dirname(destination), { recursive: true, mode: 0o700 });
  if (relative === 'libtalloc.so' || relative === 'libtalloc.so.2') {
    copySymlink(source, destination, 'libtalloc.so.2.6.0', label);
    return;
  }
  const info = regularFile(source, label);
  assert.ok((info.mode & 0o022) === 0, `${label} must not be writable by group or other`);
  cpSync(source, destination, { preserveTimestamps: true });
  chmodSync(destination, info.mode & 0o777);
}

function readInputs(arch, termuxSources, debianRootfs, aptSources, termuxLock, debianLock) {
  inputDirectory(termuxSources, 'Termux source directory');
  inputDirectory(debianRootfs, 'Debian rootfs source directory');
  inputDirectory(aptSources, 'Debian APT source directory');
  const releaseData = verifyTermuxInRelease(
    termuxLock,
    inputFile(termuxSources, 'termux-autobuilds.gpg', 'Termux release key'),
    inputFile(termuxSources, 'InRelease', 'Termux InRelease'),
  );
  assert.deepEqual(releaseData, inputFile(termuxSources, 'Release', 'Termux Release'), 'Termux Release differs from the signed InRelease');
  const expectedPackages = verifySnapshot({
    lock: termuxLock,
    arch,
    release: inputFile(termuxSources, 'Release', 'Termux Release').toString('utf8'),
    indexGzip: inputFile(termuxSources, `Packages-${arch}.gz`, 'Termux Packages index'),
    packageFiles: Object.fromEntries((termuxLock.architectures[arch] ?? []).map(item => [
      item.name,
      inputFile(termuxSources, `${item.name}.deb`, `Termux ${item.name} package`),
    ])),
  });
  const image = debianLock.architectures[arch];
  assert.ok(image, `Unsupported Debian rootfs architecture: ${arch}`);
  const layerFiles = image.layers.map((_, index) => inputFile(
    debianRootfs,
    `rootfs-${arch}-layer-${String(index).padStart(2, '0')}.tar.gz`,
    `Debian rootfs layer ${index}`,
  ));
  return {
    packages: expectedPackages,
    aptSources: resolve(aptSources),
    rootfs: {
      indexBytes: inputFile(debianRootfs, 'index.json', 'Debian OCI index'),
      manifestBytes: inputFile(debianRootfs, `manifest-${arch}.json`, 'Debian OCI manifest'),
      configBytes: inputFile(debianRootfs, `config-${arch}.json`, 'Debian OCI config'),
      layerFiles,
    },
  };
}

function metadata(arch, termuxLock, debianLock, packages, apt, installed) {
  const image = debianLock.architectures[arch];
  return {
    format_version: 2,
    architecture: arch,
    sources: {
      assembly: Object.fromEntries(['assemble-runtime.mjs', 'install-debian-packages.mjs', 'resolve-debian-packages.mjs'].map(name => [
        name, createHash('sha256').update(readFileSync(new URL(name, import.meta.url))).digest('hex'),
      ])),
      termux: {
        repository: termuxLock.repository.base_url,
        packages: packages.map(item => ({ name: item.name, version: item.version, sha256: item.sha256 })),
      },
      debian: {
        repository: debianLock.repository.name,
        reference: debianLock.repository.reference,
        index: debianLock.index.digest,
        manifest: image.manifest.digest,
        layers: image.layers.map(layer => layer.digest),
      },
      debian_apt: {
        snapshot: apt.repository.snapshot,
        inrelease_sha256: apt.repository.inrelease_sha256,
        packages: Object.entries(apt.packages).map(([name, item]) => ({ name, ...item })),
        ca_bundle: apt.caBundle,
        installed,
      },
    },
    layout: {
      rootfs: 'rootfs',
      proot: 'bin/proot',
      loader: 'libexec/proot/loader',
      libraries: ['lib/libandroid-shmem.so', 'lib/libtalloc.so', 'lib/libtalloc.so.2', 'lib/libtalloc.so.2.6.0'],
      ca_bundle: 'rootfs/etc/ssl/certs/ca-certificates.crt',
    },
  };
}

export async function assembleRuntime(outputPath, arch, {
  termuxSources,
  debianRootfs,
  aptSources,
  profile = 'python',
  termuxLock = JSON.parse(readFileSync(TERMUX_LOCK_PATH, 'utf8')),
  debianLock = JSON.parse(readFileSync(DEBIAN_LOCK_PATH, 'utf8')),
} = {}) {
  assert.ok(ARCHITECTURES.has(arch), `Unsupported runtime architecture: ${arch}`);
  assert.ok(termuxSources && debianRootfs && aptSources, 'Termux, Debian rootfs, and Debian APT source directories are required');
  const output = resolve(outputPath);
  ensureAbsent(output);
  const parent = dirname(output);
  inputDirectory(parent, 'Runtime output parent');

  const inputs = readInputs(arch, resolve(termuxSources), resolve(debianRootfs), resolve(aptSources), termuxLock, debianLock);
  const rootfsResult = await verifyRootfsSnapshot({ lock: debianLock, arch, ...inputs.rootfs });
  const apt = verifyDebianAptDirectory(inputs.aptSources, arch, inputs.rootfs.layerFiles, profile);
  const stage = mkdtempSync(join(parent, `.${output.split('/').at(-1)}.stage-`));
  let published = false;
  try {
    const rootfs = join(stage, 'rootfs');
    const bin = join(stage, 'bin');
    const loaderDirectory = join(stage, 'libexec', 'proot');
    const libraries = join(stage, 'lib');
    for (const directory of [rootfs, bin, loaderDirectory, libraries]) mkdirSync(directory, { recursive: true, mode: 0o700 });
    chmodSync(stage, 0o700);

    for (const [index, layer] of inputs.rootfs.layerFiles.entries()) {
      const layerPath = writeLayer(stage, arch, index, layer);
      try {
        const entries = listTarFile(layerPath, '--gzip', `Debian rootfs layer ${index}`);
        applyLayerWhiteouts(rootfs, entries);
        extractRootfsLayer(layerPath, rootfs, `Debian rootfs layer ${index}`);
        stripLayerWhiteoutMarkers(rootfs, entries);
      } finally {
        rmSync(layerPath, { force: true });
      }
    }

    addCertificateBundle(rootfs, apt.certificateBundle);
    pinAptSources(rootfs, apt.repository.snapshot);

    const extractRoot = mkdtempSync(join(stage, '.termux-'));
    try {
      for (const item of inputs.packages) extractDeb(
        join(resolve(termuxSources), `${item.name}.deb`),
        extractRoot,
        item.name,
      );
      const termuxRoot = join(extractRoot, 'data/data/com.termux/files/usr');
      copyRegular(join(termuxRoot, 'bin/proot'), join(bin, 'proot'), arch, 'Termux proot');
      copyRegular(join(termuxRoot, 'libexec/proot/loader'), join(loaderDirectory, 'loader'), arch, 'Termux proot loader');
      copyLibrary(termuxRoot, libraries, 'libandroid-shmem.so', 'Termux libandroid-shmem');
      copyLibrary(termuxRoot, libraries, 'libtalloc.so', 'Termux libtalloc.so');
      copyLibrary(termuxRoot, libraries, 'libtalloc.so.2', 'Termux libtalloc.so.2');
      copyLibrary(termuxRoot, libraries, 'libtalloc.so.2.6.0', 'Termux libtalloc.so.2.6.0');
    } finally {
      rmSync(extractRoot, { recursive: true, force: true });
    }

    executable(join(bin, 'proot'), arch, 'assembled proot');
    executable(join(loaderDirectory, 'loader'), arch, 'assembled proot loader');
    executable(join(rootfs, 'usr/bin/env'), arch, 'Debian rootfs env');
    const installed = installRuntimeProfile(stage, arch, apt, debianLock.architectures[arch].manifest.digest);
    const manifest = metadata(arch, termuxLock, debianLock, inputs.packages, apt, installed);
    writeFileSync(join(stage, 'manifest.json'), `${JSON.stringify(manifest, null, 2)}\n`, { mode: 0o600, flag: 'wx' });
    renameSync(stage, output);
    published = true;
    return { output, architecture: arch, manifest: rootfsResult.manifest, layers: rootfsResult.layers };
  } finally {
    if (!published) rmSync(stage, { recursive: true, force: true });
  }
}

function writeLayer(stage, arch, index, data) {
  const path = join(stage, `.rootfs-${arch}-${String(index).padStart(2, '0')}.tar.gz`);
  writeFileSync(path, data, { mode: 0o600, flag: 'wx' });
  return path;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    assert.ok([7, 8].includes(process.argv.length), 'Usage: node packaging/proot/assemble-runtime.mjs OUTPUT_DIRECTORY aarch64|arm TERMUX_SOURCE_DIRECTORY DEBIAN_ROOTFS_DIRECTORY DEBIAN_APT_SOURCE_DIRECTORY [python|all]');
    const [, , output, arch, termuxSources, debianRootfs, aptSources, profile = 'python'] = process.argv;
    console.log(JSON.stringify(await assembleRuntime(output, arch, { termuxSources, debianRootfs, aptSources, profile }), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
