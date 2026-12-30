import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { mkdtempSync, writeFileSync, rmSync, readFileSync, symlinkSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { ROOT, jsonFile, parseTag, platformMatrix, releaseTargets, assetName, sha256, schemaCompatibility } from '../packaging/release-common.mjs';
import { SMOKE_CHECKS } from '../packaging/verify-release.mjs';
import { localAssets, assertPublication, githubAPI, prepareDraft, publishDraft, latestStable } from '../packaging/publish-release.mjs';
import { nativeHostFixture } from './fixtures/native-host.mjs';
import { schemaUpgradeFixture } from './fixtures/schema-upgrade.mjs';


// 真实矩阵当前把四个目标标为本地已验证（native_smoke=false）。以下合成 identity
// 保留“linux 目标要求原生烟测证据”的旧门禁测试，防止放宽被误用为放松证据校验。
function smokeMatrix() {
  const matrix=structuredClone(jsonFile(join(ROOT,'packaging/platforms.json')));
  for(const target of matrix.targets) if(target.id==='linux_amd64'||target.id==='linux_arm64') target.native_smoke=true;
  return platformMatrix(matrix);
}
function smokePublication(t,{buildOnly=false}={}) {
  const directory=mkdtempSync(join(tmpdir(),'fls-smoke-test-'));t.after(()=>rmSync(directory,{recursive:true,force:true}));
  const identity={...parseTag('v0.1.0-dev.5'),commit:'a'.repeat(40)};
  const targets=smokeMatrix();const selected=releaseTargets(targets,'dev');
  const rows=selected.map(target=>{
    const asset=assetName(identity,target);const data=Buffer.from('Mock archive for '+target.id);writeFileSync(join(directory,asset),data);
    const full=target.native_smoke&&!buildOnly;
    return {id:target.id,asset,format:target.format,size:data.length,sha256:sha256(data),schema:schemaCompatibility(),verification:{status:full?'smoke_tested':'build_only',commit:identity.commit,checks:full?SMOKE_CHECKS:[],...(full?{native_host:nativeHostFixture(target.goos,target.goarch),schema_upgrade:schemaUpgradeFixture(target),update_fixture:{version:'0.1.1-dev.1',commit:'e'.repeat(40),archive_sha256:'f'.repeat(64)}}:{})}};
  });
  const missing=buildOnly?selected.filter(target=>target.native_smoke).map(target=>target.id):[];
  const manifest={format_version:1,...identity,web_sha256:'b'.repeat(64),schema:schemaCompatibility(),targets:rows,excluded:[],publishable:!buildOnly,missing_native_smoke:missing,...(buildOnly?{build_only_publication:true}:{})};
  writeFileSync(join(directory,'release-manifest.json'),JSON.stringify(manifest));
  writeFileSync(join(directory,'SHA256SUMS'),rows.map(row=>`${row.sha256}  ${row.asset}\n`).sort().join(''));
  writeFileSync(join(directory,'RELEASES.md'),'# Mock release\n');
  const id={...identity,targets,selected};
  return {directory,id,manifest,assets:localAssets(directory,id,buildOnly?{'allow-build-only':true}:{}).assets};
}

function publication(t) {
  const directory=mkdtempSync(join(tmpdir(),'fls-publish-test-'));t.after(()=>rmSync(directory,{recursive:true,force:true}));
  const identity={...parseTag('v0.1.0-dev.5'),commit:'a'.repeat(40)};
  const selected=releaseTargets(platformMatrix(jsonFile(join(ROOT,'packaging/platforms.json'))),'dev');
  const targets=selected.map(target=>{
    const asset=assetName(identity,target);const data=Buffer.from('Mock archive for '+target.id);writeFileSync(join(directory,asset),data);
    return {id:target.id,asset,format:target.format,size:data.length,sha256:sha256(data),schema:schemaCompatibility(),verification:{status:target.native_smoke?'smoke_tested':'build_only',commit:identity.commit,checks:target.native_smoke?SMOKE_CHECKS:[],...(target.native_smoke?{native_host:nativeHostFixture(target.goos,target.goarch),schema_upgrade:schemaUpgradeFixture(target),update_fixture:{version:'0.1.1-dev.1',commit:'e'.repeat(40),archive_sha256:'f'.repeat(64)}}:{})}};
  });
  const manifest={format_version:1,...identity,web_sha256:'b'.repeat(64),schema:schemaCompatibility(),targets,excluded:[],publishable:true,missing_native_smoke:[]};
  writeFileSync(join(directory,'release-manifest.json'),JSON.stringify(manifest));
  writeFileSync(join(directory,'SHA256SUMS'),targets.map(row=>`${row.sha256}  ${row.asset}\n`).sort().join(''));
  writeFileSync(join(directory,'RELEASES.md'),'# Mock release\n');
  return {directory,...localAssets(directory)};
}



async function mockAPI(t, manifest) {
  const state={release:null,items:[],calls:[],fetches:[],uploads:0,failUpload:0,wrongTag:false,redirect:false,hostileRedirect:false,annotated:true,transient:0,extraReleases:[]};
  const server=createServer(async(req,res)=>{
    try {
      const chunks=[];for await(const chunk of req)chunks.push(chunk);const data=Buffer.concat(chunks);
      const url=new URL(req.url,'http://mock.invalid');const path=url.pathname;
      state.calls.push({method:req.method,path,query:url.search,authorization:req.headers.authorization});
      const json=(value,status=200)=>{res.writeHead(status,{'content-type':'application/json'});res.end(JSON.stringify(value));};
      const base='/repos/fixture/fls-go';
      if(req.method==='GET' && path.startsWith(base+'/git/ref/tags/'))return json({object:{type:state.annotated?'tag':'commit',sha:state.annotated?'c'.repeat(40):state.wrongTag?'d'.repeat(40):manifest.commit}});
      if(req.method==='GET' && path.startsWith(base+'/git/tags/'))return json({object:{type:'commit',sha:state.wrongTag?'d'.repeat(40):manifest.commit}});
      if(req.method==='GET' && path.startsWith(base+'/releases/tags/'))return state.release && !state.release.draft?json(state.release):json({message:'Not Found'},404);
      if(req.method==='GET' && path===base+'/releases') {
        if(state.transient>0) {state.transient--;return json({message:'retry'},503);}
        const rows=[...(state.release?[state.release]:[]),...state.extraReleases];const start=(Number(url.searchParams.get('page'))-1)*100;
        return json(rows.slice(start,start+100));
      }
      if(req.method==='POST' && path===base+'/releases') {const body=JSON.parse(data);state.release={id:9,...body};return json(state.release,201);}
      if(req.method==='GET' && path===base+'/releases/9')return json(state.release);
      if(req.method==='GET' && path===base+'/releases/9/assets')return json(state.items.map(({data,...item})=>item));
      if(req.method==='POST' && path===base+'/releases/9/assets') {
        state.uploads++;
        if(state.failUpload===state.uploads)return json({message:'Interrupted upload'},503);
        const item={id:100+state.items.length,name:url.searchParams.get('name'),size:data.length,data};state.items.push(item);return json({id:item.id,name:item.name,size:item.size},201);
      }
      if(req.method==='GET' && path.startsWith(base+'/releases/assets/')) {
        const id=Number(path.split('/').at(-1));const item=state.items.find(item=>item.id===id);
        if(!item)return json({message:'Not Found'},404);
        if(state.redirect || state.hostileRedirect) {res.writeHead(302,{location:state.hostileRedirect?'https://untrusted.invalid/steal':`https://release-assets.githubusercontent.com/mock/${id}`});return res.end();}
        res.writeHead(200,{'content-type':'application/octet-stream'});return res.end(item.data);
      }
      if(req.method==='GET' && path.startsWith('/mock/')) {const item=state.items.find(item=>item.id===Number(path.split('/').at(-1)));return res.end(item.data);}
      if(req.method==='PATCH' && path===base+'/releases/9') {state.release={...state.release,...JSON.parse(data)};return json(state.release);}
      return json({message:'Unhandled mock route'},500);
    } catch(error) {res.writeHead(500);res.end(error.message);}
  });
  server.listen(0,'127.0.0.1');await once(server,'listening');
  t.after(()=>new Promise(resolve=>{server.close(resolve);server.closeAllConnections();}));
  const origin=`http://127.0.0.1:${server.address().port}`;
  const fetchImpl=(url,options)=>{const original=new URL(url);state.fetches.push({host:original.hostname,authorization:options.headers.Authorization,method:options.method});return fetch(origin+original.pathname+original.search,options);};
  const api=githubAPI('fixture/fls-go','mock-token',{fetchImpl,sleep:async()=>{}});
  return {state,api};
}

test('publication gate rejects incomplete targets, stale identity and invalid checksums',t=>{
  const p=publication(t);
  for(const mutate of [m=>m.publishable=false,m=>m.targets.pop(),m=>m.targets.push(m.targets[0]),m=>m.targets[0].verification.commit='0'.repeat(40),m=>m.targets[0].asset='../secret',m=>m.schema.max++,m=>m.missing_native_smoke=['linux_arm64'],m=>m.targets[3].verification.status='smoke_tested']) {
    const manifest=structuredClone(p.manifest);mutate(manifest);assert.throws(()=>assertPublication(manifest));
  }
  const path=join(p.directory,p.manifest.targets[0].asset);const original=readFileSync(path);
  writeFileSync(path,'tampered');assert.throws(()=>localAssets(p.directory),/checksum/);writeFileSync(path,original);
  writeFileSync(join(p.directory,'doc.txt'),'private');assert.throws(()=>localAssets(p.directory),/Unexpected/);rmSync(join(p.directory,'doc.txt'));
  if(process.platform!=='win32') {rmSync(path);symlinkSync(join(p.directory,'RELEASES.md'),path);assert.throws(()=>localAssets(p.directory),/linked/);}
});

test('native smoke evidence must stay complete for gated targets',t=>{
  const p=smokePublication(t);
  assert.doesNotThrow(()=>assertPublication(p.manifest,p.id));
  for(const mutate of [m=>m.targets[0].verification.checks=[],m=>delete m.targets[0].verification.update_fixture,m=>m.targets[0].verification.update_fixture.version=m.version,m=>delete m.targets[0].verification.native_host,m=>m.targets[0].verification.native_host.os_release='6.6.118-android15',m=>m.targets[0].verification.native_host.kernel.tracer_pid=42,m=>m.targets[1].verification.native_host.kernel.tracer_pid=1,m=>m.targets[1].verification.native_host.executable.interpreter='/apex/com.android.runtime/bin/linker64']) {
    const manifest=structuredClone(p.manifest);mutate(manifest);assert.throws(()=>assertPublication(manifest,p.id));
  }
});

test('experimental publication requires opt-in, honest missing smoke and all rows build-only',t=>{
  const p=smokePublication(t,{buildOnly:true});const options={'allow-build-only':true,identity:p.id};
  assert.throws(()=>assertPublication(p.manifest,p.id),/requires --allow-build-only/);
  assert.throws(()=>localAssets(p.directory,p.id),/requires --allow-build-only/);
  assert.throws(()=>assertPublication(p.manifest,p.id,{'allow-build-only':false}),/requires --allow-build-only/);
  assert.doesNotThrow(()=>assertPublication(p.manifest,p.id,options));
  for(const mutate of [m=>delete m.build_only_publication,m=>m.build_only_publication=false,m=>m.publishable=true,m=>m.missing_native_smoke=[],m=>m.missing_native_smoke.push('termux_arm64'),m=>m.targets.pop(),m=>m.targets.push(m.targets[0]),m=>m.targets[0].verification.status='smoke_tested',m=>m.targets[0].verification.status='supported',m=>m.targets[0].verification.checks=SMOKE_CHECKS,m=>m.targets[0].verification.native_host=nativeHostFixture('linux','amd64'),m=>m.targets[0].verification.update_fixture={},m=>m.targets[0].verification.schema_upgrade={},m=>m.targets[0].verification.commit='0'.repeat(40),m=>m.targets[0].sha256='invalid']) {
    const manifest=structuredClone(p.manifest);mutate(manifest);assert.throws(()=>assertPublication(manifest,p.id,options));
  }
  const path=join(p.directory,p.manifest.targets[0].asset);
  writeFileSync(path,'tampered');assert.throws(()=>localAssets(p.directory,p.id,options),/checksum/);
});

test('lite programs ship with the release only as a verified complete set',t=>{
  const p=smokePublication(t,{buildOnly:true});const options={'allow-build-only':true,identity:p.id,lite:''};
  const names=['fls-go_0.1.0-dev.5_linux_amd64_lite','fls-go_0.1.0-dev.5_linux_arm64_lite','fls-go_0.1.0-dev.5_termux_arm64_lite'];
  const lite=mkdtempSync(join(tmpdir(),'fls-lite-test-'));t.after(()=>rmSync(lite,{recursive:true,force:true}));
  const rows=names.map(name=>{const data=Buffer.from('Lite program '+name);writeFileSync(join(lite,name),data);return `${sha256(data)}  ${name}`;});
  writeFileSync(join(lite,'SHA256SUMS-lite'),rows.join('\n')+'\n');
  writeFileSync(join(lite,'lite-manifest.json'),JSON.stringify({tag:p.manifest.tag,commit:p.manifest.commit,variant:'lite',files:names.map(file=>({file}))}));
  options.lite=lite;
  const withLite=localAssets(p.directory,p.id,options);
  assert.deepEqual(withLite.assets.filter(a=>a.name.includes('_lite')).map(a=>a.name).sort(),names.slice().sort());
  assert.ok(withLite.assets.some(a=>a.name==='SHA256SUMS-lite'),'SHA256SUMS-lite must ship with the release for --variant lite installs');
  assert.ok(!withLite.assets.some(a=>a.name==='lite-manifest.json'),'lite-manifest.json stays a local record');
  assert.equal(new Set(withLite.assets.map(a=>a.name)).size,withLite.assets.length,'No duplicate published asset names');
  const firstFile=join(lite,names[0]);const original=readFileSync(firstFile);
  writeFileSync(firstFile,'tampered');assert.throws(()=>localAssets(p.directory,p.id,options),/Lite checksum mismatch/);
  writeFileSync(firstFile,original);
  rmSync(join(lite,names[2]));assert.throws(()=>localAssets(p.directory,p.id,options),/must hold/);
  writeFileSync(join(lite,names[2]),Buffer.from('Lite program '+names[2]));
  writeFileSync(join(lite,'SHA256SUMS-lite'),rows.concat([rows[0]]).join('\n')+'\n');
  assert.throws(()=>localAssets(p.directory,p.id,options),/must list each/);
  writeFileSync(join(lite,'extra.txt'),'x');assert.throws(()=>localAssets(p.directory,p.id,options),/must hold/);
  rmSync(join(lite,'extra.txt'));
  writeFileSync(join(lite,'SHA256SUMS-lite'),rows.join('\n').replace(rows[1],rows[1].replace(/^[a-f0-9]{64}/,'0'.repeat(64)))+'\n');
  assert.throws(()=>localAssets(p.directory,p.id,options),/Lite checksum mismatch/);
});

test('build-only option never relaxes rc/stable gates or standard native evidence',t=>{
  const p=smokePublication(t,{buildOnly:true});const options={'allow-build-only':true,identity:p.id};
  for(const tag of ['v0.1.0-rc.1','v0.1.0']) {
    const manifest={...p.manifest,...parseTag(tag)};
    assert.throws(()=>assertPublication(manifest,p.id,options),/only for dev/);
    assert.throws(()=>assertPublication(manifest,p.id),/requires --allow-build-only/);
  }
  const standard=smokePublication(t);
  assert.throws(()=>assertPublication(standard.manifest,standard.id,options),/manifest marker/);
  for(const row of standard.manifest.targets)row.verification={status:'build_only',commit:standard.manifest.commit,checks:[]};
  assert.throws(()=>assertPublication(standard.manifest,standard.id),/Native smoke has not passed/);
  const stable={...standard.manifest,...parseTag('v0.1.0')};
  for(const row of stable.targets)row.asset=assetName(stable,standard.id.targets.find(target=>target.id===row.id));
  assert.throws(()=>assertPublication(stable,{...standard.id,tag:'v0.1.0',version:'0.1.0',channel:'stable',selected:releaseTargets(standard.id.targets,'stable')}),/Native smoke has not passed/);
});

test('both draft preparation and publication require explicit experimental opt-in',async t=>{
  const p=smokePublication(t,{buildOnly:true});const {api,state}=await mockAPI(t,p.manifest);const options={'allow-build-only':true,identity:p.id};
  await assert.rejects(prepareDraft(api,p.manifest,p.assets),/requires --allow-build-only/);
  assert.equal(state.calls.length,0,'Default rejection contacted GitHub');
  const draft=await prepareDraft(api,p.manifest,p.assets,options);
  assert.equal(draft.state,'verified_draft');assert.equal(state.release.draft,true);
  assert.equal(state.release.prerelease,true);assert.equal(state.release.make_latest,'false');
  const writes=state.calls.length;
  await assert.rejects(publishDraft(api,draft.id,p.manifest,p.assets),/requires --allow-build-only/);
  assert.equal(state.calls.length,writes,'Default rejection contacted GitHub');
  const published=await publishDraft(api,draft.id,p.manifest,p.assets,options);
  assert.equal(published.state,'published');assert.equal(published.latest,false);
  assert.equal(state.release.prerelease,true);assert.equal(state.release.make_latest,'false');
  assert.equal(state.release.draft,false);assert.equal(p.manifest.publishable,false);
  assert.deepEqual(p.manifest.missing_native_smoke,['linux_amd64','linux_arm64']);
});

test('draft is completed, download-verified and only then published; reruns do not mutate public release',async t=>{
  const p=publication(t);const {api,state}=await mockAPI(t,p.manifest);
  const draft=await prepareDraft(api,p.manifest,p.assets);assert.equal(draft.state,'verified_draft');assert.equal(state.release.draft,true);
  assert.equal(state.items.length,p.assets.length);
  assert.ok(!state.calls.some(call=>call.method==='PATCH'));
  state.redirect=true;
  const published=await publishDraft(api,draft.id,p.manifest,p.assets);assert.equal(published.state,'published');assert.equal(state.release.draft,false);assert.equal(state.release.make_latest,'false');
  assert.ok(state.fetches.filter(call=>call.host==='release-assets.githubusercontent.com').every(call=>call.authorization===undefined));
  const uploads=state.uploads;const writes=state.calls.filter(call=>call.method==='PATCH').length;
  assert.equal((await prepareDraft(api,p.manifest,p.assets)).state,'already_published');
  assert.equal((await publishDraft(api,draft.id,p.manifest,p.assets)).state,'already_published');
  assert.equal(state.uploads,uploads);assert.equal(state.calls.filter(call=>call.method==='PATCH').length,writes);
});

test('interrupted upload keeps draft private and retry only fills missing assets',async t=>{
  const p=publication(t);const {api,state}=await mockAPI(t,p.manifest);state.failUpload=3;
  await assert.rejects(prepareDraft(api,p.manifest,p.assets),/503/);
  assert.equal(state.uploads,3,'Non-idempotent upload was retried');assert.equal(state.release.draft,true);assert.equal(state.items.length,2);
  state.failUpload=0;state.transient=1;
  assert.equal((await prepareDraft(api,p.manifest,p.assets)).state,'verified_draft');
  assert.equal(state.items.length,p.assets.length);assert.equal(state.uploads,p.assets.length+1);
  state.items[0].data=Buffer.alloc(state.items[0].size,120);
  await assert.rejects(prepareDraft(api,p.manifest,p.assets),/mismatched/);
  await assert.rejects(publishDraft(api,9,p.manifest,p.assets),/checksum/);
  assert.equal(state.release.draft,true);
});

test('remote Tag change and hostile redirect prevent publication',async t=>{
  const p=publication(t);const {api,state}=await mockAPI(t,p.manifest);
  state.wrongTag=true;await assert.rejects(prepareDraft(api,p.manifest,p.assets),/Tag commit/);assert.equal(state.release,null);
  state.wrongTag=false;await prepareDraft(api,p.manifest,p.assets);
  state.hostileRedirect=true;await assert.rejects(publishDraft(api,9,p.manifest,p.assets),/Untrusted/);
  assert.equal(state.release.draft,true);assert.ok(!state.fetches.some(call=>call.host==='untrusted.invalid'));
  state.hostileRedirect=false;state.wrongTag=true;await assert.rejects(publishDraft(api,9,p.manifest,p.assets),/Tag commit/);
  assert.equal(state.release.draft,true);
});

test('latest selection uses stable SemVer, not chronology or lexicographic order',()=>{
  assert.equal(latestStable('v1.9.0',[{tag_name:'v1.10.0',draft:false,prerelease:false}]),false);
  assert.equal(latestStable('v2.0.0',[{tag_name:'v1.99.99',draft:false,prerelease:false}]),true);
  assert.equal(latestStable('v3.0.0-dev.1',[]),false);
  assert.equal(latestStable('v1.0.0',[{tag_name:'v9.0.0',draft:true,prerelease:false},{tag_name:'not-semver',draft:false,prerelease:false}]),true);
});

test('release pagination, download 404 and invalid IDs do not silently pass',async t=>{
  const p=publication(t);const {api,state}=await mockAPI(t,p.manifest);
  state.extraReleases=Array.from({length:101},(_,id)=>({id:id+1,tag_name:`v1.0.${id}`,draft:false,prerelease:false}));
  const releases=await api.releases();assert.equal(releases.length,101);assert.ok(state.calls.some(call=>call.query.includes('page=2')));
  await assert.rejects(api.download(100),/404/);
  assert.throws(()=>api.download(-1),/object ID/);
  assert.equal(latestStable('v1.0.99',releases),false);
});
