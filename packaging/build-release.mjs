import { parseArgs } from 'node:util';
import { readFileSync, writeFileSync, mkdirSync, mkdtempSync, rmSync, existsSync } from 'node:fs';
import { join, resolve, relative } from 'node:path';
import { ROOT, context, webSnapshot, goTool, goModules, releaseDirectory, command, assetName, ldflags, sha256, jsonFile, writeExclusive, githubOutputs } from './release-common.mjs';
import { buildAndroidModule } from './android-module.mjs';
import { ensureModuleRootfs } from './module-rootfs.mjs';

function notices(root,go,modules,lock) {
  const license=(directory)=> {
    for (const name of ['LICENSE','LICENSE.md','LICENSE.txt','LICENSE-MIT','license','license.md']) if(existsSync(join(directory,name))) return readFileSync(join(directory,name),'utf8');
    throw new Error('Missing third party license: '+directory);
  };
  const goroot=command(go,['env','GOROOT'],{cwd:root}).trim();
  const parts=['THIRD PARTY NOTICES\n\nGo standard library\n'+license(goroot)];
  const iconLicense=join(root,'web/public/FLS-ICON-LICENSE.txt');
  if(existsSync(iconLicense))parts.push('FLS icon\n'+readFileSync(iconLicense,'utf8'));
  for(const module of modules.filter(module=>!module.Main)) {
    parts.push(`${module.Path} ${module.Version}\n${license(module.Dir)}`);
    const bundled=join(module.Dir,'LICENSE-3RD-PARTY.md');
    if(existsSync(bundled))parts.push(readFileSync(bundled,'utf8'));
  }
  for(const [path,pkg] of Object.entries(lock.packages).filter(([path,pkg])=>path && !pkg.dev && !pkg.optional)) parts.push(`${path.replace(/^node_modules\//,'')} ${pkg.version}\n${license(join(root,'web',path))}`);
  return parts.join('\n\n========================================\n\n')+'\n';
}

export function buildRelease(root, options) {
  const identity=context(root,options.tag,options.commit,{targets:options.targets});
  return buildReleasePackages(root,options,identity);
}

export function buildReleasePackages(root, options, identity) {
  const webDist=resolve(root,options['web-dist'] ?? 'web/dist');
  webSnapshot(root,webDist,identity);
  const go=goTool(root,identity.toolchains.go);
  const selected=options.target ? identity.selected.filter(target=>target.id===options.target) : identity.selected;
  if(selected.length===0)throw new Error('Target is not enabled for this channel');
  const out=releaseDirectory(root,options.out,true);
  mkdirSync(out,{recursive:true});
  const modules=goModules(root,go);
  const lock=jsonFile(join(root,'web/package-lock.json'));
  const thirdParty=notices(root,go,modules,lock);
  const results=[];
  for(const target of selected) {
    const staging=mkdtempSync(join(out,'.stage-'));
    try {
      const binaryPath=join(staging,'fls-go');
      command(go,['build','-trimpath','-ldflags',ldflags(identity),'-o',binaryPath,'./cmd/fls-go'],{cwd:root,env:{...process.env,GOOS:target.goos,GOARCH:target.goarch,CGO_ENABLED:String(target.cgo),SOURCE_DATE_EPOCH:String(identity.epoch)}});
      writeFileSync(join(staging,'THIRD_PARTY_NOTICES'),thirdParty);
      writeFileSync(join(staging,'RUNNING.md'),readFileSync(join(root,'docs/RUNNING.md')));
      if(existsSync(join(root,'LICENSE'))) writeFileSync(join(staging,'LICENSE'),readFileSync(join(root,'LICENSE')));
      const archive=join(out,assetName(identity,target));
      const temporary=`${staging}.${target.format}`;
      try {
        if(target.id==='android_module_arm64') {
          // The module ZIP must ship the locked rootfs; fetch verifies every
          // OCI descriptor against debian-rootfs.lock.json before packing.
          const rootfsPath=ensureModuleRootfs(root);
          buildAndroidModule({root,go,binaryPath,outputPath:temporary,version:identity.version,epoch:identity.epoch,rootfsPath});
        } else {
          command(go,['run','./packaging/archive','pack','--from',staging,'--root-name',`fls-go_${identity.version}_${target.id}`,'--format',target.format,'--epoch',String(identity.epoch),'--out',temporary],{cwd:root});
        }
        writeExclusive(archive,readFileSync(temporary));
      } finally {rmSync(temporary,{force:true});}
      results.push({target:target.id,asset:assetName(identity,target),status:'build_only',sha256:sha256(readFileSync(archive))});
    } finally {rmSync(staging,{recursive:true,force:true});}
  }
  return results;
}
if(process.argv[1] && resolve(process.argv[1])===join(ROOT,'packaging/build-release.mjs')) {
  try {
    const {values}=parseArgs({options:{tag:{type:'string'},commit:{type:'string'},target:{type:'string'},'web-dist':{type:'string'},out:{type:'string'}},allowPositionals:false});
    const rows=buildRelease(ROOT,values);
    githubOutputs({asset_paths:rows.map(row=>relative(ROOT,join(resolve(ROOT,values.out??'dist/release'),row.asset)).replaceAll('\\','/')).join('\n')});
    console.log(JSON.stringify(rows,null,2));
  }
  catch(error){console.error(error.message);process.exitCode=1;}
}
