import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { ROOT, goTool, jsonFile } from './release-common.mjs';

export async function mfaSmoke(initialURL,admin,{restart}={}) {
  let url=initialURL;
  const scratch=mkdtempSync(join(tmpdir(),'fls-mfa-client-'));
  const binary=join(scratch,process.platform==='win32'?'otp.exe':'otp');
  const generate=(secret,at)=>{
    const result=spawnSync(binary,[],{input:JSON.stringify({secret,at}),encoding:'utf8',timeout:5000});
    assert.equal(result.status,0,'Synthetic OTP client failed');
    const code=result.stdout.trim();assert.match(code,/^[0-9]{6}$/);return code;
  };
  const get=(path,headers={})=>fetch(url+'/api/v1/'+path,{headers,signal:AbortSignal.timeout(5000)});
  const post=async(path,body,headers={})=>{
    const send=()=>fetch(url+'/api/v1/'+path,{method:'POST',headers:{'Content-Type':'application/json',Origin:url,...headers},body:JSON.stringify(typeof body==='function'?body():body),signal:AbortSignal.timeout(5000)});
    let response=await send();
    if(response.status===429 && (await response.clone().json()).error?.code==='rate_limited') {
      const seconds=Number(response.headers.get('retry-after'));assert.ok(seconds>0&&seconds<=60);
      await new Promise(resolve=>setTimeout(resolve,(seconds+1)*1000));response=await send();
    }
    return response;
  };
  const login=async credential=>{
    const response=await post('auth/login',{username:"admin",password:credential,mode:'bearer'});assert.equal(response.status,200);
    const data=(await response.json()).data;assert.match(data.session_token,/^[a-f0-9]{64}$/);return {Authorization:'Bearer '+data.session_token};
  };
  try {
    const build=spawnSync(goTool(ROOT,jsonFile(join(ROOT,'packaging/toolchains.json')).go),['build','-trimpath','-o',binary,'./packaging/totp-code'],{cwd:ROOT,encoding:'utf8',timeout:120000});
    assert.equal(build.status,0,build.stderr||build.error?.message);
    let headers=await login(admin);
    const state=await get('settings/auth',headers);assert.equal(state.status,200);
    const revision=(await state.json()).data.revision;
    const enrollment=await post('settings/totp/enrollment',{current_password:admin,revision},headers);assert.equal(enrollment.status,201);
    const secret=(await enrollment.json()).data;
    assert.match(secret.uri,/^otpauth:\/\/totp\//);
    const confirmed=await post('settings/totp/confirm',()=>({enrollment_id:secret.enrollment_id,code:generate(secret.secret,Math.floor(Date.now()/1000))}),headers);assert.equal(confirmed.status,200);
    assert.equal((await get('auth/session',headers)).status,401);
    const pending=await post('auth/login',{username:"admin",password:admin,mode:'bearer',remember:true});assert.equal(pending.status,202);
    assert.equal(pending.headers.get('set-cookie'),null);
    const challenge=(await pending.json()).data;assert.equal(challenge.verification_required,true);assert.equal(challenge.session_token,undefined);
    assert.equal((await get('tasks')).status,401);
    if(restart)url=await restart();
    const rejected=await post('auth/verify',{challenge_id:challenge.challenge.challenge_id,code:'bad'});assert.equal(rejected.status,400);
    let at;
    const verified=await post('auth/verify',()=>{at=Math.floor(Date.now()/1000)+30;return {challenge_id:challenge.challenge.challenge_id,code:generate(secret.secret,at)};});assert.equal(verified.status,200);
    const session=(await verified.json()).data;assert.equal(session.session.verification,'verified');
    headers={Authorization:'Bearer '+session.session_token};assert.equal((await get('auth/session',headers)).status,200);
    assert.equal((await post('auth/verify',{challenge_id:challenge.challenge.challenge_id,code:generate(secret.secret,at)})).status,401);
    // Wait until a new in-window counter is available; never bypass anti-replay.
    const nextCounter=Math.floor(at/30)+1;
    const wait=Math.max(0,(nextCounter-1)*30000-Date.now()+100);
    if(wait)await new Promise(resolve=>setTimeout(resolve,wait));
    assert.equal((await post('settings/totp/disable',()=>({current_password:admin,revision:revision+1,code:generate(secret.secret,Math.floor(Date.now()/1000)+30)}),headers)).status,200);
    assert.equal((await get('auth/session',headers)).status,401);
    headers=await login(admin);
    const next='synthetic-rotated-password';
    assert.equal((await post('settings/password',{current_password:admin,new_password:next,revision:revision+2},headers)).status,200);
    assert.equal((await get('auth/session',headers)).status,401);
    assert.equal((await post('auth/login',{username:"admin",password:admin,mode:'bearer'})).status,401);
    headers=await login(next);
    assert.equal((await post('settings/password',{current_password:next,new_password:admin,revision:revision+3},headers)).status,200);
    assert.equal((await get('auth/session',headers)).status,401);
  } finally {rmSync(scratch,{recursive:true,force:true});}
}
