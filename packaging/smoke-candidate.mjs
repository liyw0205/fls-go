import assert from 'node:assert/strict';
import { copyFileSync, mkdirSync, mkdtempSync, writeFileSync, symlinkSync, realpathSync } from 'node:fs';
import { dirname, join, relative, sep } from 'node:path';
import { ROOT, command, context, releaseDirectory, jsonFile, parseTag, sha256, readRegular } from './release-common.mjs';
import { buildRelease } from './build-release.mjs';
import { buildWeb } from './build-web.mjs';

// This is a controlled upgrade fixture, never a Release artifact. It has a
// separate Git commit/Tag and a real Web/binary build with a higher version.
export function buildSmokeCandidate(root,identity,target) {
  context(root,identity.tag,identity.commit);
  const parent=releaseDirectory(root,'dist/smoke-candidates',true);mkdirSync(parent,{recursive:true});
  const fixture=mkdtempSync(join(parent,target.id+'-'));
  assert.ok(relative(root,fixture).startsWith('dist'+sep));
  const files=command('git',['ls-files','-z'],{cwd:root}).split('\0').filter(Boolean);
  for(const file of files) {mkdirSync(dirname(join(fixture,file)),{recursive:true});copyFileSync(join(root,file),join(fixture,file));}
  const base=identity.base.split('.');base[2]=String(BigInt(base[2])+1n);
  const tag='v'+base.join('.')+'-dev.1';parseTag(tag);
  for(const name of ['web/package.json','web/package-lock.json']) {
    const data=jsonFile(join(fixture,name));data.version=base.join('.');
    if(data.packages)data.packages[''].version=data.version;
    writeFileSync(join(fixture,name),JSON.stringify(data,null,2)+'\n');
  }
  const git=args=>command('git',args,{cwd:fixture,env:{...process.env,GIT_AUTHOR_DATE:new Date((identity.epoch+1)*1000).toISOString(),GIT_COMMITTER_DATE:new Date((identity.epoch+1)*1000).toISOString()}}).trim();
  git(['init','-b','main']);
  assert.equal(realpathSync(git(['rev-parse','--show-toplevel'])),realpathSync(fixture));
  assert.notEqual(realpathSync(fixture),realpathSync(root));assert.notEqual(realpathSync(fixture),realpathSync(ROOT));
  git(['add','--',...files]);
  git(['-c','user.name=Smoke Fixture','-c','user.email=fixture@example.invalid','commit','-m','Synthetic upgrade candidate']);
  const commit=git(['rev-parse','HEAD']);git(['tag',tag]);
  writeFileSync(join(fixture,'.git/info/exclude'),'/web/node_modules\n');
  symlinkSync(join(root,'web/node_modules'),join(fixture,'web/node_modules'),'junction');
  buildWeb(fixture,{tag,commit});
  const [row]=buildRelease(fixture,{tag,commit,target:target.id});
  const archive=join(fixture,'dist/release',row.asset);const checksums=join(fixture,'dist/release/SHA256SUMS');
  writeFileSync(checksums,`${sha256(readRegular(archive))}  ${row.asset}\n`);
  return {root:fixture,tag,commit,archive,checksums};
}
