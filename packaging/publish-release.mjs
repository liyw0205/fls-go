import assert from 'node:assert/strict';
import { readdirSync, appendFileSync } from 'node:fs';
import { resolve, join } from 'node:path';
import { parseArgs } from 'node:util';
import { ROOT, parseTag, context, platformMatrix, releaseTargets, assetName, readRegular, sha256, jsonFile, schemaCompatibility, assertSchemaUpgrade } from './release-common.mjs';
import { SMOKE_CHECKS, assertUpdateFixture } from './verify-release.mjs';
import { assertNativeHost } from './native-host.mjs';

export function assertPublication(manifest, identity, options={}) {
  const parsed=parseTag(manifest.tag);
  const buildOnly=options['allow-build-only']===true;
  if(buildOnly) {
    assert.equal(parsed.channel,'dev','Build-only publication is allowed only for dev releases');
    assert.equal(manifest.build_only_publication,true,'Explicit experimental build-only manifest marker is required');
    assert.equal(manifest.publishable,false,'Build-only publication must not claim the standard release gate passed');
  } else assert.ok(!manifest.build_only_publication,'Experimental build-only publication requires --allow-build-only');
  const targets=identity?.targets??platformMatrix(jsonFile(join(ROOT,'packaging/platforms.json')));
  const selected=identity?.selected??releaseTargets(targets,parsed.channel);
  assert.equal(manifest.format_version,1,'Unknown release manifest version');
  assert.deepEqual([manifest.version,manifest.channel],[parsed.version,parsed.channel],'Release identity mismatch');
  assert.ok((buildOnly || manifest.publishable===true) && /^[a-f0-9]{40}$/.test(manifest.commit),'Release gate has not passed');
  if(identity)assert.deepEqual([manifest.tag,manifest.commit],[identity.tag,identity.commit],'Validated source identity mismatch');
  assert.ok(/^[a-f0-9]{64}$/.test(manifest.web_sha256),'Invalid Web digest');
  assert.deepEqual(manifest.schema,schemaCompatibility(),'Invalid release schema');
  const missing=buildOnly?selected.filter(target=>target.native_smoke).map(target=>target.id):[];
  if(buildOnly)assert.ok(missing.length>0,'Build-only publication requires an unmet native smoke gate');
  assert.deepEqual(manifest.missing_native_smoke,missing,'Native smoke is missing or incorrectly reported');
  assert.ok(Array.isArray(manifest.targets),'Missing target list');
  assert.deepEqual(manifest.targets.map(target=>target.id).sort(),selected.map(target=>target.id).sort(),'Missing or duplicate publication target');
  for(const row of manifest.targets) {
    const target=selected.find(target=>target.id===row.id);
    assert.deepEqual([row.asset,row.format,row.schema],[assetName(parsed,target),target.format,manifest.schema],'Invalid publication target');
    assert.ok(Number.isSafeInteger(row.size) && row.size>0 && row.size<=128*1024*1024 && /^[a-f0-9]{64}$/.test(row.sha256),'Invalid archive digest or size');
    assert.equal(row.verification?.commit,manifest.commit,'Stale platform verification');
    if(buildOnly) {
      assert.deepEqual(row.verification,{status:'build_only',commit:manifest.commit,checks:[]},'Build-only publication must contain only build-only verification, without native claims');
      continue;
    }
    assert.ok(['build_only','smoke_tested','supported'].includes(row.verification.status),'Invalid platform verification');
    if(row.verification.status!=='build_only')assertNativeHost(target,row.verification.native_host);
    if(target.native_smoke) {
      assert.ok(['smoke_tested','supported'].includes(row.verification.status),'Native smoke has not passed');
      assert.ok(Array.isArray(row.verification.checks) && SMOKE_CHECKS.every(check=>row.verification.checks.includes(check)),'Incomplete publication smoke');
      assertUpdateFixture(row.verification.update_fixture,manifest,row.sha256);
      assertSchemaUpgrade(row.verification.schema_upgrade,target,manifest.schema);
    }
  }
}
export function localAssets(directory, identity, options={}) {
  const manifest=JSON.parse(readRegular(join(directory,'release-manifest.json'),4*1024*1024));
  assertPublication(manifest,identity,options);
  const names=[...manifest.targets.map(target=>target.asset),'SHA256SUMS','release-manifest.json','RELEASES.md'].sort();
  assert.equal(new Set(names).size,names.length,'Duplicate release assets');
  assert.deepEqual(readdirSync(directory).sort(),names,'Unexpected publication artifact');
  const assets=names.map(name=>{assert.ok(/^[A-Za-z0-9_.-]+$/.test(name),'Unsafe asset name');const data=readRegular(join(directory,name));return {name,data,size:data.length,sha256:sha256(data)};});
  for(const target of manifest.targets) {const asset=assets.find(asset=>asset.name===target.asset);assert.deepEqual([asset.size,asset.sha256],[target.size,target.sha256],'Publication checksum mismatch');}
  const sums=manifest.targets.map(target=>`${target.sha256}  ${target.asset}\n`).sort().join('');
  assert.equal(assets.find(asset=>asset.name==='SHA256SUMS').data.toString(),sums,'Checksum list mismatch');
  if(options.lite!==undefined) assets.push(...liteAssets(manifest,options));
  return {manifest,assets};
}
// Lite variants ship beside the release as a separate program set: three
// bare binaries whose digests the installer verifies via SHA256SUMS-lite
// (published as an asset too); lite-manifest.json stays a local record.
function liteAssets(manifest, options) {
  const directory=resolve(options.lite);
  const targets=platformMatrix(jsonFile(join(ROOT,'packaging/platforms.json'))).filter(target=>target.enabled && target.id!=='android_module_arm64');
  assert.equal(targets.length,3,'Lite publication expects exactly three bare-program targets');
  const names=targets.map(target=>`fls-go_${manifest.version}_${target.id}_lite`);
  const present=readdirSync(directory).sort();
  assert.deepEqual(present,[...names,'SHA256SUMS-lite','lite-manifest.json'].sort(),'Lite directory must hold the five programs, one checksum file and the variant manifest');
  const variant=JSON.parse(readRegular(join(directory,'lite-manifest.json'),1024*1024).toString());
  assert.deepEqual([variant.tag,variant.commit,variant.variant],[manifest.tag,manifest.commit,'lite'],'Lite manifest identity mismatch');
  assert.deepEqual(variant.files.map(row=>row.file).sort(),names.slice().sort(),'Lite manifest files mismatch');
  const sums=readRegular(join(directory,'SHA256SUMS-lite'),16*1024).toString();
  return names.map(name=>{
    const rows=sums.split('\n').filter(line=>line.trim() && line.trim().split(/\s+/)[1]===name);
    assert.equal(rows.length,1,'SHA256SUMS-lite must list each Lite program exactly once: '+name);
    assert.match(rows[0].trim(),new RegExp('^[a-f0-9]{64}  '+name.replaceAll(/[.*+?^${}()|[\]\\]/g,'\\$&')+'$'),'Invalid SHA256SUMS-lite row for '+name);
    const data=readRegular(join(directory,name));
    assert.equal(sha256(data),rows[0].trim().split(/\s+/)[0],'Lite checksum mismatch: '+name);
    return {name,data,size:data.length,sha256:sha256(data)};
  }).concat([(() => {
    // The installer's --variant lite path downloads SHA256SUMS-lite from the
    // release, so it ships as a published asset (lite-manifest.json stays a
    // local integrity record only, matching the v0.1.2-dev.1 asset set).
    const sumsData=readRegular(join(directory,'SHA256SUMS-lite'),16*1024);
    return {name:'SHA256SUMS-lite',data:sumsData,size:sumsData.length,sha256:sha256(sumsData)};
  })()]);
}
function checkRelease(release,manifest) {
  assert.ok(Number.isSafeInteger(release.id) && release.id>0,'Invalid remote release identity');
  assert.equal(typeof release.draft,'boolean','Invalid remote draft state');
  assert.deepEqual([release.tag_name,release.target_commitish,release.prerelease],[manifest.tag,manifest.commit,manifest.channel!=='stable'],'Remote Tag/commit/channel mismatch');
}
async function verifyRemote(api,release,assets) {
  const remote=await api.assets(release.id);
  assert.equal(new Set(remote.map(asset=>asset.name)).size,remote.length,'Duplicate remote asset');
  assert.ok(remote.every(asset=>assets.some(expected=>expected.name===asset.name)),'Unexpected remote asset');
  for(const expected of assets) {
    const actual=remote.find(asset=>asset.name===expected.name);assert.ok(actual,'Missing remote asset: '+expected.name);
    assert.equal(actual.size,expected.size,'Remote asset size mismatch');
    assert.equal(sha256(await api.download(actual.id)),expected.sha256,'Remote download checksum mismatch');
  }
}
export async function prepareDraft(api,manifest,assets,options={}) {
  assertPublication(manifest,options.identity,options);
  assert.equal(await api.tagCommit(manifest.tag),manifest.commit,'Remote Tag commit mismatch');
  let release=await api.byTag(manifest.tag);
  if(!release)release=await api.create({tag_name:manifest.tag,target_commitish:manifest.commit,name:'fls-go '+manifest.tag,draft:true,prerelease:manifest.channel!=='stable',make_latest:'false',body:assets.find(asset=>asset.name==='RELEASES.md').data.toString()});
  checkRelease(release,manifest);
  if(!release.draft) {await verifyRemote(api,release,assets);return {id:release.id,state:'already_published'};}
  const remote=await api.assets(release.id);
  assert.equal(new Set(remote.map(asset=>asset.name)).size,remote.length,'Duplicate remote asset');
  assert.ok(remote.every(asset=>assets.some(expected=>expected.name===asset.name)),'Unexpected remote asset');
  for(const asset of assets) {
    const existing=remote.find(remote=>remote.name===asset.name);
    if(existing) {assert.equal(existing.size,asset.size);assert.equal(sha256(await api.download(existing.id)),asset.sha256,'Refusing to replace a mismatched asset');}
    else await api.upload(release.id,asset);
  }
  await verifyRemote(api,release,assets);
  return {id:release.id,state:'verified_draft'};
}
export function latestStable(candidate,releases) {
  const value=parseTag(candidate);if(value.channel!=='stable')return false;
  const tuple=tag=>{const value=parseTag(tag);return value.base.split('.').map(BigInt);};
  const current=tuple(candidate);
  return !releases.filter(release=>!release.draft && !release.prerelease).some(release=>{let other;try {if(parseTag(release.tag_name).channel!=='stable')return false;other=tuple(release.tag_name);}catch{return false;}for(let index=0;index<3;index++){if(other[index]!==current[index])return other[index]>current[index];}return false;});
}
export async function publishDraft(api,id,manifest,assets,options={}) {
  assertPublication(manifest,options.identity,options);
  assert.equal(await api.tagCommit(manifest.tag),manifest.commit,'Remote Tag commit mismatch');
  const release=await api.release(id);checkRelease(release,manifest);await verifyRemote(api,release,assets);
  if(!release.draft)return {id,state:'already_published'};
  const latest=latestStable(manifest.tag,await api.releases());
  assert.equal(await api.tagCommit(manifest.tag),manifest.commit,'Remote Tag changed before publication');
  const published=await api.update(id,{draft:false,prerelease:manifest.channel!=='stable',make_latest:latest?'true':'false'});
  checkRelease(published,manifest);assert.equal(published.draft,false,'Draft did not become public');
  return {id,state:'published',latest};
}
export function githubAPI(repository,token,{fetchImpl=fetch,sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms))}={}) {
  assert.ok(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repository),'Explicit GitHub repository is required');assert.ok(token,'Publish token is required');
  const prefix=`/repos/${repository}`;
  const request=async(method,path,body,binary=false,upload=false,missing=false)=> {
    let url=new URL((upload?'https://uploads.github.com':'https://api.github.com')+path);
    let response;
    for(let redirects=0;redirects<=5;redirects++) {
      for(let attempt=0;attempt<3;attempt++) {
        try {
          response=await fetchImpl(url.href,{method,redirect:'manual',headers:{...(['api.github.com','uploads.github.com'].includes(url.hostname)?{Authorization:'Bearer '+token}:{}),Accept:binary?'application/octet-stream':'application/vnd.github+json','X-GitHub-Api-Version':'2022-11-28',...(body?{'Content-Type':Buffer.isBuffer(body)?'application/octet-stream':'application/json'}:{})},body:body?(Buffer.isBuffer(body)?body:JSON.stringify(body)):undefined,signal:AbortSignal.timeout(30000)});
        } catch(error) { if(method!=='GET' || attempt===2)throw error;await sleep(250*2**attempt);continue; }
        if(method==='GET' && [429,502,503,504].includes(response.status) && attempt<2) {await response.body?.cancel();await sleep(250*2**attempt);continue;}
        break;
      }
      if(![301,302,303,307,308].includes(response.status))break;
      await response.body?.cancel();
      assert.ok(method==='GET' && binary && redirects<5,'Unexpected GitHub redirect');
      url=new URL(response.headers.get('location'),url);
      assert.ok(url.protocol==='https:' && !url.username && !url.password && !url.port && ['release-assets.githubusercontent.com','objects.githubusercontent.com'].includes(url.hostname),'Untrusted asset redirect');
    }
    if(response.status===404 && missing)return null;
    if(!response.ok)throw new Error(`GitHub request failed: ${response.status}`);
    assert.ok(Number(response.headers.get('content-length')??0)<=128*1024*1024,'GitHub response size exceeded');
    let size=0;const chunks=[];for await(const chunk of response.body){size+=chunk.length;if(size>128*1024*1024)throw new Error('GitHub response size exceeded');chunks.push(chunk);}
    const data=Buffer.concat(chunks);return binary?data:JSON.parse(data.toString());
  };
  const pages=async(path)=> {const rows=[];for(let page=1;page<=100;page++){const batch=await request('GET',`${path}?per_page=100&page=${page}`);assert.ok(Array.isArray(batch) && batch.length<=100);rows.push(...batch);if(batch.length<100)return rows;}throw new Error('GitHub pagination limit exceeded');};
  const id=value=>{assert.ok(Number.isSafeInteger(value) && value>0,'Invalid GitHub object ID');return value;};
  const tagCommit=async tag=>{
    parseTag(tag);let reference=(await request('GET',prefix+'/git/ref/tags/'+encodeURIComponent(tag))).object;
    for(let depth=0;depth<=8;depth++) {
      assert.ok(reference && /^[a-f0-9]{40}$/.test(reference.sha),'Invalid remote Tag object');
      if(reference.type==='commit')return reference.sha;
      assert.ok(reference.type==='tag' && depth<8,'Unsupported remote Tag object');
      reference=(await request('GET',prefix+'/git/tags/'+reference.sha)).object;
    }
  };
  const byTag=async tag=>{
    parseTag(tag);const release=await request('GET',prefix+'/releases/tags/'+encodeURIComponent(tag),null,false,false,true);
    if(release)return release;
    const matches=(await pages(prefix+'/releases')).filter(release=>release.tag_name===tag);
    assert.ok(matches.length<=1,'Duplicate remote Tag release');return matches[0]??null;
  };
  return {tagCommit,byTag,create:body=>request('POST',prefix+'/releases',body),assets:value=>pages(prefix+`/releases/${id(value)}/assets`),download:value=>request('GET',prefix+`/releases/assets/${id(value)}`,null,true),upload:(value,asset)=>request('POST',prefix+`/releases/${id(value)}/assets?name=${encodeURIComponent(asset.name)}`,asset.data,false,true),release:value=>request('GET',prefix+`/releases/${id(value)}`),releases:()=>pages(prefix+'/releases'),update:(value,body)=>request('PATCH',prefix+`/releases/${id(value)}`,body)};
}
if(process.argv[1] && resolve(process.argv[1])===join(ROOT,'packaging/publish-release.mjs')) {
  try {
    const {values}=parseArgs({options:{phase:{type:'string'},directory:{type:'string'},id:{type:'string'},lite:{type:'string'},'allow-build-only':{type:'boolean',default:false}},allowPositionals:false});
    assert.ok(['prepare','publish'].includes(values.phase),'Unknown publication phase');
    const identity=context(ROOT,process.env.TAG,process.env.COMMIT);
    const {manifest,assets}=localAssets(resolve(values.directory??'dist/release'),identity,values);
    assert.deepEqual([manifest.tag,manifest.commit],[process.env.TAG,process.env.COMMIT],'Publication does not match validated workflow identity');
    const api=githubAPI(process.env.GITHUB_REPOSITORY,process.env.GITHUB_TOKEN);
    const result=values.phase==='prepare'?await prepareDraft(api,manifest,assets,values):await publishDraft(api,Number(values.id),manifest,assets,values);
    if(process.env.GITHUB_OUTPUT)appendFileSync(process.env.GITHUB_OUTPUT,`release_id=${result.id}\n`);
    console.log(JSON.stringify(result));
  } catch(error){console.error(error.message);process.exitCode=1;}
}
