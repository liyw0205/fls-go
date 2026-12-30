// Publishes the module update manifest: regenerates the repository-root
// version.json so Magisk/KernelSU managers pointing at module.prop updateJson
// offer exactly the assets of the newest published module release.
//
// Run after publish-release succeeds, then commit and push:
//   node packaging/update-version-json.mjs --tag v0.1.3 --commit <40-hex> [--check]
//
// --check verifies the committed file without writing (release gate hook).
import assert from 'node:assert/strict';
import { readFileSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { parseArgs } from 'node:util';
import { ROOT, command, parseTag } from './release-common.mjs';

export const VERSION_JSON_PATH = 'version.json';
export const UPDATE_JSON_URL = 'https://raw.githubusercontent.com/liyw0205/fls-go/main/version.json';
export const REPOSITORY = 'liyw0205/fls-go';

export function renderVersionJson(root, tag, commit) {
  const parsed = parseTag(tag);
  assert.match(commit ?? '', /^[a-f0-9]{40}$/, 'Release commit must be a full Git object ID');
  // Match the release identity rule: versionCode is the tag commit's epoch,
  // identical to the flashed module.prop versionCode (Android epoch bounds).
  const versionCode = Number(command('git', ['show', '-s', '--format=%ct', commit], { cwd: root }).trim());
  assert.ok(Number.isSafeInteger(versionCode) && versionCode >= 315532800 && versionCode <= 2147483647, 'Module epoch is out of Android range');
  const asset = `fls-go_${parsed.version}_android_module_arm64.zip`;
  return {
    version: parsed.version,
    versionCode,
    zipUrl: `https://github.com/${REPOSITORY}/releases/download/${parsed.tag}/${asset}`,
    changelog: `https://github.com/${REPOSITORY}/releases/download/${parsed.tag}/RELEASES.md`,
  };
}

export function updateVersionJson(root = ROOT, { tag, commit, check = false } = {}) {
  const value = renderVersionJson(root, tag, commit);
  const path = join(root, VERSION_JSON_PATH);
  const rendered = JSON.stringify(value, null, 2) + '\n';
  if (check) {
    assert.equal(readFileSync(path, 'utf8'), rendered, `${VERSION_JSON_PATH} is stale for ${tag}; rerun without --check and commit`);
    return { ...value, changed: false };
  }
  writeFileSync(path, rendered, { mode: 0o644 });
  return { ...value, changed: true };
}

if (process.argv[1] && resolve(process.argv[1]) === join(ROOT, 'packaging/update-version-json.mjs')) {
  try {
    const { values } = parseArgs({ options: { tag: { type: 'string' }, commit: { type: 'string' }, check: { type: 'boolean', default: false } }, allowPositionals: false });
    assert.ok(values.tag && values.commit, 'Usage: node packaging/update-version-json.mjs --tag vX.Y.Z --commit <sha> [--check]');
    console.log(JSON.stringify(updateVersionJson(ROOT, values), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
