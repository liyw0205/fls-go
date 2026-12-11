import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';

export async function videoSmoke(base,password) {
  const login=await fetch(base+'/api/v1/auth/login',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:'admin',password,mode:'bearer'}),signal:AbortSignal.timeout(5000)});
  assert.equal(login.status,200);
  const token=(await login.json()).data.session_token;
  const ref=()=>randomBytes(16).toString('hex');
  const call=async(method,path,body,status=200,id=ref())=>{
    const headers={Authorization:'Bearer '+token};
    if(body){headers['Content-Type']='application/json';headers['X-Request-ID']=id;headers['Idempotency-Key']=id;}
    const response=await fetch(base+'/api/v1/'+path,{method,headers,body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(5000)});
    assert.equal(response.status,status);
    return await response.json();
  };
  try {
    assert.deepEqual((await call('GET','video/sources')).data.items,[{id:'missav',name:'MissAV',url:'https://missav.ai/',account_mode:'external_only',favorites_mode:'local',remote_sync:false}]);
    const id=ref();const title='synthetic-video-'+id;
    const body={source_id:'missav',url:'https://missav.ai/synthetic-'+id,title};
    const original=(await call('POST','video/favorites',body,201,id)).data;
    const favorite=original.result.favorite;assert.equal(favorite.revision,1);
    assert.equal((await call('POST','video/favorites',body,201,id)).data.id,original.id);
    assert.equal((await call('POST','video/favorites',body,409)).error.code,'favorite_exists');
    assert.equal((await call('GET','video/favorites?q='+title)).data.total,1);
    const updated=(await call('PUT','video/favorites/'+favorite.id,{title:title+'-edited',revision:1})).data;
    assert.equal(updated.result.favorite.revision,2);
    assert.equal((await call('DELETE','video/favorites/'+favorite.id,{revision:1},409)).error.code,'stale_revision');
    const current=(await call('GET','video/favorites/'+favorite.id)).data;assert.equal(current.revision,2);
    assert.equal((await call('GET','operations/by-request/'+id)).data.result.favorite.revision,1);
    const deletion=ref();
    assert.equal((await call('DELETE','video/favorites/'+favorite.id,{revision:2},200,deletion)).data.result.deleted,true);
    assert.equal((await call('DELETE','video/favorites/'+favorite.id,{revision:2},200,deletion)).data.result.deleted,true);
    assert.equal((await call('GET','video/favorites?q='+title)).data.total,0);
    assert.equal((await call('GET','operations/by-request/'+id)).data.result.favorite.revision,1);
    assert.equal((await call('POST','video/favorites',{...body,url:'https://evil.test/synthetic'},400)).error.code,'invalid_request');
  } finally {await call('POST','auth/logout',{});}
}
