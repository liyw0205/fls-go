import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readFileSync, existsSync } from 'node:fs';
import { createRequire } from 'node:module';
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
        for(const path of step.run.matchAll(/(?:packaging|tests)\/[A-Za-z0-9_.-]+\.mjs/g))assert.ok(existsSync(join(ROOT,path[0])),'Missing workflow executable: '+path[0]);
      }
      if(step.env?.GITHUB_TOKEN)assert.ok(release && ['create-draft','publish-release'].includes(id) && step.run.startsWith('node packaging/publish-release.mjs'),'Token outside publication command');
    }
    assert.ok(command(job).includes('npm install --global npm@'+toolchains.npm));
  }
  const quality=workflow.jobs[release?'quality-go':'go'];const source=command(quality);
  assert.ok(source.includes('go test -count=1 -p 1') && source.includes('go test -race -count=1 -p 1'),'Argon2 tests must not compete across packages on bounded runners');
  for(const gate of ['go test -count=1','go vet','go test -race','govulncheck@'+toolchains.govulncheck,'actionlint@'+toolchains.actionlint,'tests/service-smoke.mjs','test:e2e'])assert.ok(source.includes(gate),'Quality gate missing: '+gate);
  const download=steps(quality).findIndex(step=>step.with?.name==='web-dist' && step.with.path==='web/dist');
  assert.ok(download>=0 && download<steps(quality).findIndex(step=>step.run?.startsWith('go test')),'Go checks must consume this Web dist first');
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
  const go=command(ci.jobs.go);for(const gate of ['go test -count=1','go vet','go test -race','govulncheck@'+toolchains.govulncheck,'actionlint@'+toolchains.actionlint,'tests/service-smoke.mjs','test:e2e'])assert.ok(go.includes(gate),'Missing '+gate);
  assert.ok(web.includes('tests/installer.test.mjs'),'Linux installer tests must run in CI');
  const root=steps(ci.jobs.go).find(step=>step.name==='Isolated Linux root PATH regression');
  assert.equal(root?.if,"matrix.target == 'linux_amd64'");
  assert.ok(root.run.includes('sudo env FLS_REQUIRE_ROOT_PATH_TEST=1') && root.run.includes('--test-name-pattern "Linux root prefers"'));
  assert.ok(steps(ci.jobs.go).some(step=>step.with?.name==='web-dist' && step.with.path==='web/dist'));
  assert.ok(!JSON.stringify(ci).includes('publish-release.mjs'));
});

test('Local quick gate covers formatting, Web checks and cached Go tests without release-only gates',()=>{
  const path=join(ROOT,'scripts/check-local.sh');assert.ok(existsSync(path));
  const script=readFileSync(path,'utf8');
  for(const gate of ['git diff --check','gofmt','npm --prefix web run typecheck','npm --prefix web run test','npm --prefix web run build','"$GO" test "$@"'])assert.ok(script.includes(gate),'Local quick gate missing '+gate);
  for(const gate of ['-race','govulncheck','test:e2e','npm audit'])assert.ok(!script.includes(gate),'Heavy gate belongs to manual CI or release validation: '+gate);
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
  for(const mutate of [w=>w.permissions.contents='write',w=>w.jobs['quality-go'].steps[0].uses='actions/checkout@main',w=>w.jobs['build-matrix']['continue-on-error']=true,w=>w.jobs['verify-assets'].steps.at(-1).with.path='.',w=>w.jobs['quality-web'].env.GITHUB_TOKEN='secret',w=>w.jobs['build-matrix'].steps.find(step=>step.run?.includes('build-release')).run+=' ${{ github.ref_name }}',w=>w.jobs['quality-go'].steps.find(step=>step.run?.includes('go test -race')).run='echo skipped',w=>w.jobs['verify-assets'].needs.pop(),w=>w.jobs['verify-assets'].steps.find(step=>step.run?.includes('verify-release')).run='node packaging/verify-release.mjs']) {
    const workflow=structuredClone(original);mutate(workflow);assert.throws(()=>audit(workflow,true));
  }
});
