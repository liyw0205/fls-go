import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';

export async function notificationSmoke(initialURL,admin,{restart}={}) {
  let url=initialURL;
  const codes=[];
  let unknown=false;
  const bot='12345:synthetic_smoke_bot_token_123456';
  const server=createServer(async(request,response)=>{
    try {
      assert.equal(request.method,'POST');assert.equal(request.url,'/bot'+bot+'/sendMessage');
      const chunks=[];for await(const chunk of request)chunks.push(chunk);
      const data=JSON.parse(Buffer.concat(chunks).toString());assert.equal(data.chat_id,'-12345');
      const match=/^fls-go verification code: ([0-9]{6})\. Expires in 5 minutes\.$/.exec(data.text);assert.ok(match);
      codes.push(match[1]);response.setHeader('Content-Type','application/json');
      response.end(unknown?'not-json':JSON.stringify({ok:true,result:{message_id:codes.length}}));
    } catch {response.statusCode=400;response.end(JSON.stringify({ok:false}));}
  });
  server.listen(0,'127.0.0.1');await once(server,'listening');
  const get=(path,headers={})=>fetch(url+'/api/v1/'+path,{headers,signal:AbortSignal.timeout(5000)});
  const send=async(method,path,body,headers={})=>{
    const request=()=>fetch(url+'/api/v1/'+path,{method,headers:{'Content-Type':'application/json',Origin:url,...headers},body:JSON.stringify(body),signal:AbortSignal.timeout(5000)});
    let response=await request();
    if(response.status===429&&(await response.clone().json()).error?.code==='rate_limited'){
      const seconds=Number(response.headers.get('retry-after'));assert.ok(seconds>0&&seconds<=60);
      await new Promise(resolve=>setTimeout(resolve,(seconds+1)*1000));response=await request();
    }
    return response;
  };
  const post=(path,body,headers)=>send('POST',path,body,headers);
  const login=async()=>{
    const response=await post('auth/login',{username:"admin",password:admin,mode:'bearer'});assert.equal(response.status,200);
    return {Authorization:'Bearer '+(await response.json()).data.session_token};
  };
  const waitForResend=async challenge=>{
    const delay=Math.max(0,Date.parse(challenge.resend_at)-Date.now()+1000);assert.ok(delay<=62000);
    if(delay)await new Promise(resolve=>setTimeout(resolve,delay));
  };
  try {
    let headers=await login();
    const state=await get('settings/auth',headers);assert.equal(state.status,200);const revision=(await state.json()).data.revision;
    const configured=await send('PUT','settings/auth/notification',{current_password:admin,revision,telegram:{api_base:'http://127.0.0.1:'+server.address().port,chat_id:'-12345',bot_token:bot}},headers);
    assert.equal(configured.status,200);assert.equal((await get('auth/session',headers)).status,401);
    headers=await login();
    const enrollment=await post('settings/auth/notification/enrollment',{current_password:admin,revision:revision+1},headers);
    assert.equal(enrollment.status,202);const enrolled=(await enrollment.json()).data.challenge;assert.equal(enrolled.delivery_status,'sent');assert.equal(codes.length,1);
    assert.equal((await post('settings/auth/notification/confirm',{challenge_id:enrolled.challenge_id,code:codes.at(-1)},headers)).status,200);
    assert.equal((await get('auth/session',headers)).status,401);
    await waitForResend(enrolled);
    unknown=true;
    const pending=await post('auth/login',{username:"admin",password:admin,mode:'bearer',remember:true});assert.equal(pending.status,202);assert.equal(pending.headers.get('set-cookie'),null);
    const challenge=(await pending.json()).data.challenge;assert.equal(challenge.method,'notification');assert.equal(challenge.delivery_status,'unknown');assert.equal(codes.length,2);
    const oldCode=codes.at(-1);
    if(restart)url=await restart();
    assert.equal((await get('tasks')).status,401);
    const rejected=await post('auth/verify',{challenge_id:challenge.challenge_id,code:oldCode});assert.equal(rejected.status,503);assert.equal((await rejected.json()).error.code,'notification_unknown');assert.equal(codes.length,2);
    await waitForResend(challenge);unknown=false;
    const resent=await post('auth/resend-code',{challenge_id:challenge.challenge_id});assert.equal(resent.status,202);
    const refreshed=(await resent.json()).data.challenge;assert.equal(refreshed.challenge_id,challenge.challenge_id);assert.equal(refreshed.expires_at,challenge.expires_at);assert.equal(refreshed.delivery_status,'sent');assert.equal(codes.length,3);assert.notEqual(codes.at(-1),oldCode);
    assert.equal((await post('auth/verify',{challenge_id:challenge.challenge_id,code:oldCode})).status,400);
    const verified=await post('auth/verify',{challenge_id:challenge.challenge_id,code:codes.at(-1)});assert.equal(verified.status,200);
    const session=(await verified.json()).data;assert.equal(session.session.verification,'verified');assert.match(session.session_token,/^[a-f0-9]{64}$/);
    headers={Authorization:'Bearer '+session.session_token};assert.equal((await get('auth/session',headers)).status,200);
    assert.equal((await post('settings/auth/notification/disable',{current_password:admin,revision:revision+2},headers)).status,200);
    assert.equal((await get('auth/session',headers)).status,401);
  } finally {server.closeAllConnections();await new Promise(resolve=>server.close(resolve));}
}
