import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copyFileSync, readFileSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { execFileSync, spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { ROOT, jsonFile } from '../packaging/release-common.mjs';

const YAML=createRequire(join(ROOT,'web/package.json'))('yaml');
const actions=jsonFile(join(ROOT,'packaging/actions.json'));const toolchains=jsonFile(join(ROOT,'packaging/toolchains.json'));
const load=name=>YAML.parse(readFileSync(join(ROOT,'.github/workflows',name+'.yml'),'utf8'),{uniqueKeys:true});
const steps=job=>job.steps??[];
const command=job=>steps(job).filter(step=>step.run).map(step=>step.run).join('\n');
const expectCheckout=job=>{
  const checkout=steps(job).find(step=>step.uses?.startsWith('actions/checkout@'));assert.ok(checkout);
  assert.equal(checkout.with['fetch-depth'],0);assert.equal(checkout.with['persist-credentials'],false);
  assert.equal(checkout.env.GIT_CONFIG_VALUE_0,'false','Platform line endings must not change lockfile bytes');
};

function audit(workflow,release) {
  assert.deepEqual(workflow.permissions,{contents:'read'});
  assert.equal(workflow.defaults.run.shell,'bash');
  assert.ok(!('pull_request_target' in workflow.on));
  for(const [id,job] of Object.entries(workflow.jobs)) {
    expectCheckout(job);assert.ok(job['timeout-minutes']>0);
    assert.ok(!job['continue-on-error']);
    if(job.strategy)assert.equal(job.strategy['fail-fast'],false);
    assert.ok(!job.env?.GITHUB_TOKEN,'Publishing token cannot be job-wide');
    if(job.permissions) {
      assert.ok(release && ['create-draft','publish-release'].includes(id),'Write permission outside publication');
      assert.deepEqual(job.permissions,{contents:'write'});
    }
    for(const step of steps(job)) {
      assert.ok(!step['continue-on-error']);
      if(step.uses) {
        const [action,sha]=step.uses.split('@');assert.equal(sha,actions[action]?.sha,'Action is not fixed to reviewed full SHA');assert.match(sha,/^[a-f0-9]{40}$/);
        if(action==='actions/setup-node')assert.equal(step.with['node-version'],toolchains.node);
        if(action==='actions/setup-go') {assert.equal(step.with['go-version-file'],'go.mod');assert.equal(step.with.cache,false);}
        if(action==='actions/upload-artifact') {assert.equal(step.with['if-no-files-found'],'error');assert.equal(step.with['include-hidden-files'],false);assert.ok(!['.','./','**','**/*'].includes(step.with.path));}
      }
      if(step.run) {
        assert.ok(!step.run.includes('${{'),'Event values may not be interpolated into shell source');
        assert.ok(!/(?:doc\/|\.ai-memory\/|--clobber|curl\s.*\|\s*sh)/.test(step.run),'Unsafe upload or command');
        for(const path of step.run.matchAll(/(?:packaging|tests|scripts)\/[A-Za-z0-9_.-]+\.mjs/g))assert.ok(existsSync(join(ROOT,path[0])),'Missing workflow executable: '+path[0]);
      }
      if(step.env?.GITHUB_TOKEN)assert.ok(release && ['create-draft','publish-release'].includes(id) && step.run.startsWith('node packaging/publish-release.mjs'),'Token outside publication command');
    }
    assert.ok(command(job).includes('npm install --global npm@'+toolchains.npm));
  }
  const quality=workflow.jobs[release?'quality-go':'go'];const source=command(quality);
  assert.ok(command(workflow.jobs[release?'quality-web':'web']).includes('tests/test-layout.test.mjs'),'Root test layout must be checked before Go gates');
  assert.ok(source.includes('node scripts/go-tests.mjs test -count=1 -p 1') && source.includes('node scripts/go-tests.mjs test -race -count=1 -p 1'),'Argon2 tests must not compete across packages on bounded runners');
  for(const gate of ['node scripts/go-tests.mjs test -count=1','node scripts/go-tests.mjs vet','node scripts/go-tests.mjs test -race','govulncheck@'+toolchains.govulncheck,'actionlint@'+toolchains.actionlint,'tests/service-smoke.mjs','test:e2e'])assert.ok(source.includes(gate),'Quality gate missing: '+gate);
  const download=steps(quality).findIndex(step=>step.with?.name==='web-dist' && step.with.path==='web/dist');
  assert.ok(download>=0 && download<steps(quality).findIndex(step=>step.run?.startsWith('node scripts/go-tests.mjs test')),'Go checks must consume this Web dist first');
  if(release) {
    assert.deepEqual(workflow.jobs['verify-assets'].needs,['validate-tag','quality-web','quality-go','build-web','build-matrix','smoke-matrix']);
    assert.ok(command(workflow.jobs['verify-assets']).includes('--require-smoke'),'Native smoke may not be optional');
    assert.deepEqual(workflow.jobs['publish-release'].needs,['validate-tag','verify-assets','create-draft']);
  }
}

test('CI uses the native matrix, same Web dist, all quality gates and no publication',()=>{
  const ci=load('ci');audit(ci,false);
  assert.deepEqual(Object.keys(ci.on),['workflow_dispatch']);
  assert.deepEqual(ci.jobs.go.needs,['web']);
  assert.deepEqual(ci.jobs.go.strategy.matrix.include.map(row=>row.target),['linux_amd64','linux_arm64','windows_amd64']);
  const web=command(ci.jobs.web);assert.equal(web.match(/packaging\/build-web\.mjs/g).length,1);
  assert.ok(web.includes('typecheck') && web.includes('run test') && web.includes('audit'));
  const go=command(ci.jobs.go);for(const gate of ['node scripts/go-tests.mjs test -count=1','node scripts/go-tests.mjs vet','node scripts/go-tests.mjs test -race','govulncheck@'+toolchains.govulncheck,'actionlint@'+toolchains.actionlint,'tests/service-smoke.mjs','test:e2e'])assert.ok(go.includes(gate),'Missing '+gate);
  assert.ok(web.includes('tests/installer.test.mjs'),'Linux installer tests must run in CI');
  const root=steps(ci.jobs.go).find(step=>step.name==='Isolated Linux root PATH regression');
  assert.equal(root?.if,"matrix.target == 'linux_amd64'");
  assert.ok(root.run.includes('sudo env FLS_REQUIRE_ROOT_PATH_TEST=1') && root.run.includes('--test-name-pattern "Linux root prefers"'));
  assert.ok(steps(ci.jobs.go).some(step=>step.with?.name==='web-dist' && step.with.path==='web/dist'));
  assert.ok(!JSON.stringify(ci).includes('publish-release.mjs'));
});

test('Native file validation is manual Windows-only, immutable and non-publishing',()=>{
  const workflow=load('native-file-updates');
  assert.deepEqual(Object.keys(workflow.on),['workflow_dispatch']);
  assert.deepEqual(workflow.permissions,{contents:'read'});
  assert.deepEqual(Object.keys(workflow.jobs),['windows-files']);
  const job=workflow.jobs['windows-files'];expectCheckout(job);
  assert.equal(job['runs-on'],'windows-2022');assert.equal(job['timeout-minutes'],20);
  assert.ok(!job.strategy && !job['continue-on-error']);
  assert.equal(workflow.concurrency['cancel-in-progress'],false);
  for(const step of steps(job)) {
    assert.ok(!step['continue-on-error'] && !step.env?.GITHUB_TOKEN);
    if(step.uses) {
      const [action,sha]=step.uses.split('@');assert.equal(sha,actions[action]?.sha);
      if(action==='actions/setup-node')assert.equal(step.with['node-version'],toolchains.node);
      if(action==='actions/setup-go')assert.deepEqual(step.with,{'go-version-file':'go.mod',cache:false});
      if(action==='actions/upload-artifact') {
        assert.equal(step.if,'always()');assert.equal(step.with.path,'coverage/native-files');
        assert.equal(step.with['if-no-files-found'],'error');assert.equal(step.with['include-hidden-files'],false);
      }
    }
  }
  assert.equal(command(job),'node packaging/native-file-updates.mjs');
  assert.ok(!JSON.stringify(workflow).includes('publish-release'));
});

test('Android module candidate is manual, commit-bound, least-privilege and non-publishing',()=>{
  const workflow=load('android-module-candidate');
  assert.deepEqual(Object.keys(workflow.on),['workflow_dispatch']);
  assert.deepEqual(workflow.permissions,{contents:'read'});
  assert.deepEqual(Object.keys(workflow.jobs),['candidate']);
  const job=workflow.jobs.candidate;expectCheckout(job);
  assert.equal(job['runs-on'],'ubuntu-24.04-arm');assert.equal(job['timeout-minutes'],240);
  assert.ok(!job.permissions && !job['continue-on-error']);
  assert.equal(workflow.concurrency['cancel-in-progress'],false);
  const source=steps(job).find(step=>step.name==='Require clean main tip');
  assert.ok(source?.run.includes('refs/heads/main') && source.run.includes('origin/main') && source.run.includes('GITHUB_SHA'));
  const build=steps(job).find(step=>step.run?.includes('packaging/build-module-candidate.mjs'));
  assert.ok(build && build.env.SOURCE_COMMIT==='${{ github.sha }}' && build.env.RUN_ID==='${{ github.run_id }}');
  for(const gate of ['fetch-termux-sources.mjs','fetch-debian-rootfs.mjs','fetch-debian-apt.mjs','assemble-runtime.mjs','all'])assert.ok(command(job).includes(gate),'Candidate build is missing '+gate);
  const builder=readFileSync(join(ROOT,'packaging/build-module-candidate.mjs'),'utf8');
  for(const gate of ['pack-module','inspect-module','tag: \'\'','origin/main','PROFILE_PACKAGES.all'])assert.ok(builder.includes(gate),'Candidate builder is missing '+gate);
  for(const step of steps(job))if(step.uses){const [action,sha]=step.uses.split('@');assert.equal(sha,actions[action]?.sha,'Candidate action is not pinned');assert.match(sha,/^[a-f0-9]{40}$/);}
  const uploads=steps(job).filter(step=>step.uses?.startsWith('actions/upload-artifact@'));
  assert.equal(uploads.length,1);assert.equal(uploads[0].with.path,'dist/android-module-candidate/artifact/*');assert.equal(uploads[0].with['retention-days'],7);
  assert.ok(!JSON.stringify(workflow).includes('publish-release.mjs'));
  assert.ok(!JSON.stringify(workflow).includes('contents: write'));
  assert.ok(!command(job).includes('git tag'));
});

test('Local quick gate covers formatting, Web checks and cached Go tests without release-only gates',()=>{
  const path=join(ROOT,'scripts/check-local.sh');assert.ok(existsSync(path));
  const script=readFileSync(path,'utf8');
  for(const gate of ['git diff --check','git diff --cached --check','gofmt','npm --prefix web run typecheck','npm --prefix web run test','npm --prefix web run build','GO="$GO" node scripts/go-tests.mjs test -p "${GO_TEST_PARALLEL:-2}" "$@"','tests/test-layout.test.mjs'])assert.ok(script.includes(gate),'Local quick gate missing '+gate);
  for(const gate of ['-race','govulncheck','test:e2e','npm audit'])assert.ok(!script.includes(gate),'Heavy gate belongs to manual CI or release validation: '+gate);
});

function localFixture(t) {
  const root=mkdtempSync(join(tmpdir(),'fls local check ')),bin=join(root,'tools'),calls=join(root,'calls.jsonl');
  t.after(()=>rmSync(root,{recursive:true,force:true}));
  const localGo='doc/tools/toolchains/go1.26.12/go/bin';
  for(const path of ['scripts','web/node_modules/.bin','tools',localGo,'internal/fixture','tests/go/internal/fixture'])mkdirSync(join(root,path),{recursive:true});
  copyFileSync(join(ROOT,'scripts/check-local.sh'),join(root,'scripts/check-local.sh'));
  copyFileSync(join(ROOT,'scripts/go-tests.mjs'),join(root,'scripts/go-tests.mjs'));
  writeFileSync(join(root,'internal/fixture/fixture.go'),'package fixture\n');
  writeFileSync(join(root,'tests/go/internal/fixture/fixture_test.go'),'package fixture\n');
  const source=join(root,'main file.go');writeFileSync(source,'package main\n');
  writeFileSync(join(root,'web/node_modules/.bin/vue-tsc'),'#!/bin/sh\n',{mode:0o700});
  execFileSync('git',['init','-q'],{cwd:root});execFileSync('git',['add','--','main file.go'],{cwd:root});
  const quote=value=>`'${value.replaceAll("'","'\\''")}'`;
  writeFileSync(join(root,'mock.mjs'),`import {appendFileSync} from 'node:fs';
const [tool,...args]=process.argv.slice(2);
appendFileSync(process.env.CHECK_CALLS,JSON.stringify({tool,args})+'\\n');
if(tool.endsWith('gofmt')&&process.env.CHECK_UNFORMATTED)console.log(args.at(-1));
if(tool===process.env.CHECK_FAIL||(tool==='pinned-go'&&args[0]!=='version'&&process.env.CHECK_FAIL==='go-test'))process.exit(7);
`);
  const wrapper=tool=>`#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(root,'mock.mjs'))} ${quote(tool)} "$@"\n`;
  for(const tool of ['npm','node','go','gofmt'])writeFileSync(join(bin,tool),wrapper(tool),{mode:0o700});
  writeFileSync(join(bin,'node'),`#!/bin/sh\nif [ "$1" = scripts/go-tests.mjs ]; then exec ${quote(process.execPath)} "$@"; fi\n${wrapper('node').split('\n').slice(1).join('\n')}`,{mode:0o700});
  writeFileSync(join(root,localGo,'go'),wrapper('pinned-go'),{mode:0o700});
  writeFileSync(join(root,localGo,'gofmt'),wrapper('pinned-gofmt'),{mode:0o700});
  const env={...process.env,PATH:bin+':'+process.env.PATH,GO:'',GOFMT:'',CHECK_CALLS:calls,CHECK_FAIL:'',CHECK_UNFORMATTED:''};
  const run=(args=[],extra={})=>{
    writeFileSync(calls,'');
    return spawnSync('sh',[join(root,'scripts/check-local.sh'),...args],{cwd:root,env:{...env,...extra},encoding:'utf8',timeout:15000});
  };
  const recorded=()=>readFileSync(calls,'utf8').trim().split('\n').filter(Boolean).map(line=>{
    const call=JSON.parse(line),index=call.args.indexOf('-overlay');
    if(index>=0) {assert.ok(!existsSync(call.args[index+1]),'Temporary overlay must be removed');call.args.splice(index,2);}
    return call;
  });
  return {root,source,run,recorded};
}

const localTest=(name,fn)=>test(name,{skip:process.platform==='win32'?'POSIX local check script':false},fn);

localTest('Local check reuses dependencies, preserves spaced paths and runs cached bounded Go tests',t=>{
  const f=localFixture(t),result=f.run(['./internal/store','./internal/schema']);assert.equal(result.status,0,result.stderr);
  const calls=f.recorded();
  assert.deepEqual(calls.filter(c=>c.tool==='npm').map(c=>c.args),['typecheck','test','build'].map(name=>['--prefix','web','run',name]));
  assert.ok(calls.some(c=>c.tool==='pinned-go'&&c.args[0]==='version'),'Use the available project Go toolchain');
  assert.deepEqual(calls.find(c=>c.tool==='pinned-gofmt'&&c.args.at(-1)==='main file.go').args,['-l','main file.go']);
  assert.deepEqual(calls.at(-1),{tool:'pinned-go',args:['test','-p','2','./internal/store','./internal/schema']});
  assert.equal(f.run().status,0);assert.deepEqual(f.recorded().at(-1).args,['test','-p','2','./cmd/...','./internal/...']);
  assert.equal(f.run([],{GO_TEST_PARALLEL:'4'}).status,0);assert.deepEqual(f.recorded().at(-1).args,['test','-p','4','./cmd/...','./internal/...']);
});

localTest('Local check rejects staged whitespace and formatting errors before Web or Go checks',t=>{
  const f=localFixture(t);writeFileSync(f.source,'package main \n');execFileSync('git',['add','--','main file.go'],{cwd:f.root});
  assert.notEqual(f.run().status,0);assert.deepEqual(f.recorded(),[{tool:'pinned-go',args:['version']}]);
  writeFileSync(f.source,'package main\n');execFileSync('git',['add','--','main file.go'],{cwd:f.root});
  const result=f.run([],{CHECK_UNFORMATTED:'1'});assert.notEqual(result.status,0);assert.match(result.stderr,/main file\.go/);
  assert.ok(f.recorded().every(c=>c.tool==='pinned-go'||c.tool==='pinned-gofmt'));
});

localTest('Local check tolerates source removal and propagates failed checks',t=>{
  const f=localFixture(t);rmSync(f.source);
  assert.equal(f.run().status,0);assert.ok(!f.recorded().some(c=>c.tool==='gofmt'));
  assert.equal(f.run([],{CHECK_FAIL:'npm'}).status,7);assert.ok(!f.recorded().some(c=>c.tool==='go'));
  assert.equal(f.run([],{CHECK_FAIL:'go-test'}).status,7);
});

test('Release binds all jobs to validated Tag commit and enforces the complete gate graph',()=>{
  const release=load('release');audit(release,true);
  assert.ok(command(release.jobs['quality-web']).includes('tests/installer.test.mjs'),'Linux installer tests must run before publication');
  assert.ok(command(release.jobs['quality-web']).includes('sudo env FLS_REQUIRE_ROOT_PATH_TEST=1'),'Root PATH regression must not be skipped by an unprivileged runner');
  assert.deepEqual(release.on.push.tags,['v*']);assert.equal(release.on.workflow_dispatch.inputs.dry_run.default,true);assert.equal(release.concurrency['cancel-in-progress'],false);
  const expected={
    'quality-web':['validate-tag'],'build-web':['validate-tag','quality-web'],
    'quality-go':['validate-tag','quality-web','build-web'],'build-matrix':['validate-tag','build-web'],
    'smoke-matrix':['validate-tag','build-web','build-matrix'],
    'verify-assets':['validate-tag','quality-web','quality-go','build-web','build-matrix','smoke-matrix'],
    'create-draft':['validate-tag','build-web','verify-assets'],'publish-release':['validate-tag','verify-assets','create-draft'],
  };
  for(const [name,needs] of Object.entries(expected)) {
    const job=release.jobs[name];assert.deepEqual(job.needs,needs);
    assert.equal(steps(job).find(step=>step.uses?.startsWith('actions/checkout@')).with.ref,'${{ needs.validate-tag.outputs.commit }}');
    assert.equal(job.env.TAG,'${{ needs.validate-tag.outputs.tag }}');assert.equal(job.env.COMMIT,'${{ needs.validate-tag.outputs.commit }}');
  }
  assert.equal(release.jobs['build-matrix'].strategy.matrix,'${{ fromJSON(needs.validate-tag.outputs.matrix) }}');
  assert.equal(release.jobs['smoke-matrix'].strategy.matrix,'${{ fromJSON(needs.validate-tag.outputs.smoke_matrix) }}');
  assert.ok(command(release.jobs['verify-assets']).includes('--require-smoke'));
  for(const name of ['create-draft','publish-release'])assert.equal(release.jobs[name].if,"github.event_name == 'push' || (github.event_name == 'workflow_dispatch' && inputs.dry_run == false)");
  assert.equal(Object.values(release.jobs).flatMap(steps).filter(step=>step.run?.includes('packaging/build-web.mjs')).length,1,'Release dist must be built exactly once');
});

test('quality and artifact audit rejects malicious or incomplete workflow variants',()=>{
  const original=load('release');
  for(const mutate of [w=>w.permissions.contents='write',w=>w.jobs['quality-go'].steps[0].uses='actions/checkout@main',w=>w.jobs['build-matrix']['continue-on-error']=true,w=>w.jobs['verify-assets'].steps.at(-1).with.path='.',w=>w.jobs['quality-web'].env.GITHUB_TOKEN='secret',w=>w.jobs['build-matrix'].steps.find(step=>step.run?.includes('build-release')).run+=' ${{ github.ref_name }}',w=>w.jobs['quality-go'].steps.find(step=>step.run?.includes('node scripts/go-tests.mjs test -race')).run='echo skipped',w=>w.jobs['verify-assets'].needs.pop(),w=>w.jobs['verify-assets'].steps.find(step=>step.run?.includes('verify-release')).run='node packaging/verify-release.mjs']) {
    const workflow=structuredClone(original);mutate(workflow);assert.throws(()=>audit(workflow,true));
  }
});
