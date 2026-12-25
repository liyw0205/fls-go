import assert from 'node:assert/strict';
import { parseArgs } from 'node:util';
import { join, resolve } from 'node:path';
import { ROOT, command, context, jsonFile, webSnapshot, githubOutputs } from './release-common.mjs';

export function buildWeb(root,options) {
  const toolchains=jsonFile(join(root,'packaging/toolchains.json'));
  assert.equal(process.versions.node,toolchains.node,'Unpinned Node toolchain');
  assert.equal(command('npm',['--version'],{cwd:root}).trim(),toolchains.npm,'Unpinned npm toolchain');
  let identity;
  if(options.ci) {
    const commit=options.commit;
    assert.ok(/^[a-f0-9]{40}$/.test(commit),'Invalid CI commit');
    assert.equal(command('git',['rev-parse','HEAD'],{cwd:root}).trim(),commit,'CI checkout identity mismatch');
    const base=jsonFile(join(root,'web/package.json')).version;
    const version=options.version??base+'-dev.0';
    assert.ok(version===base+'-dev.0'||new RegExp('^'+base.replaceAll('.','\\.')+'-dev\\.[1-9][0-9]*$').test(version),'Invalid CI build version');
    identity={version,commit,toolchains};
  } else identity=context(root,options.tag,options.commit,{targets:options.targets});
  command('npm',['--prefix','web','run','build'],{cwd:root,env:{...process.env,VITE_APP_VERSION:identity.version,VITE_APP_COMMIT:identity.commit}});
  return webSnapshot(root,join(root,'web/dist'),identity);
}
if(process.argv[1] && resolve(process.argv[1])===join(ROOT,'packaging/build-web.mjs')) {
  try {
    const {values}=parseArgs({options:{ci:{type:'boolean',default:false},tag:{type:'string'},commit:{type:'string'}},allowPositionals:false});
    const web=buildWeb(ROOT,values);githubOutputs({web_sha: web.sha256});console.log(JSON.stringify(web,null,2));
  } catch(error){console.error(error.message);process.exitCode=1;}
}
