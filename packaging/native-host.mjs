import assert from 'node:assert/strict';
import { openSync, readSync, closeSync } from 'node:fs';
import { type, release, machine } from 'node:os';

function prefix(path,limit) {
  const fd=openSync(path,'r');
  try {const data=Buffer.alloc(limit);return data.subarray(0,readSync(fd,data,0,limit,0));}
  finally {closeSync(fd);}
}
const probe=action=>{try{return action();}catch(error){return {error:error.code??error.message};}};
const textProbe=path=>probe(()=>prefix(path,4096).toString('utf8').trim());
const cpu=machine=>({x86_64:'amd64',AMD64:'amd64',aarch64:'arm64',arm64:'arm64',ARM64:'arm64'}[machine]);

export function inspectHostExecutable(path) {
  const data=prefix(path,64*1024);
  if(data.length>=64 && data.subarray(0,4).equals(Buffer.from([0x7f,0x45,0x4c,0x46]))) {
    assert.ok(data[4]===2 && data[5]===1,'Native Node requires a 64-bit little-endian ELF');
    const arch=({62:'amd64',183:'arm64'})[data.readUInt16LE(18)];assert.ok(arch,'Unknown Node ELF machine');
    const offset=Number(data.readBigUInt64LE(32));const count=data.readUInt16LE(56);
    assert.ok(data.readUInt16LE(54)===56 && count>0 && count<=128 && Number.isSafeInteger(offset) && offset>=64 && offset+count*56<=data.length,'Invalid Node ELF program headers');
    let interpreter=null;
    for(let index=0;index<count;index++) {
      const header=offset+index*56;if(data.readUInt32LE(header)!==3)continue;
      assert.equal(interpreter,null,'Duplicate Node ELF interpreter');
      const start=Number(data.readBigUInt64LE(header+8));const size=Number(data.readBigUInt64LE(header+32));
      assert.ok(Number.isSafeInteger(start) && start>=0 && size>1 && size<=4096 && start+size<=data.length,'Invalid Node ELF interpreter bounds');
      const bytes=data.subarray(start,start+size);
    assert.ok(bytes.at(-1)===0 && bytes.subarray(0,-1).every(byte=>byte>=0x21 && byte<=0x7e),'Invalid Node ELF interpreter');
      interpreter=bytes.subarray(0,-1).toString('ascii');
    }
    return {format:'elf',arch,interpreter};
  }
  throw new Error('Native smoke requires an ELF Node executable');
}
export function collectNativeHost() {
  const host={format_version:1,platform:process.platform,arch:process.arch,os_type:type(),os_release:release(),os_machine:machine(),executable:probe(()=>inspectHostExecutable(process.execPath))};
  if(host.os_type==='Linux') {
    host.kernel={type:textProbe('/proc/sys/kernel/ostype'),release:textProbe('/proc/sys/kernel/osrelease'),tracer_pid:probe(()=>{
      const match=prefix('/proc/self/status',64*1024).toString('utf8').match(/^TracerPid:\s*([0-9]+)$/m);
      assert.ok(match,'Missing Linux tracer evidence');return Number(match[1]);
    })};
  }
  return host;
}
// These independent observations reject accidental compatibility labels.
// They are not attestation against a malicious runner or forged report.
export function assertNativeHost(target,host) {
  assert.ok(host?.format_version===1,'Missing native host evidence');
  assert.ok(target.goos==='linux' && ['amd64','arm64'].includes(target.goarch),'Unsupported native smoke host');
  assert.deepEqual([host.platform,host.arch],['linux',target.goarch==='amd64'?'x64':'arm64'],'Native smoke requires the actual target host');
  assert.equal(host.os_type,'Linux','Native kernel type mismatch');
  assert.equal(cpu(host.os_machine),target.goarch,'Native kernel CPU mismatch');
  assert.ok(typeof host.os_release==='string' && host.os_release.length>0 && host.os_release.length<=512 && !/android/i.test(host.os_release),'Android kernel is not a native Linux release runner');
  assert.deepEqual([host.executable?.format,host.executable?.arch],['elf',target.goarch],'Native Node executable format/CPU evidence mismatch');
  const interpreter=host.executable.interpreter;
  assert.ok(typeof interpreter==='string' && /^\/(?:lib|usr\/lib)(?:32|64)?\//.test(interpreter) && !/android|bionic|\/linker(?:64)?$/i.test(interpreter),'Bionic or unknown Node loader is not a native Linux release runner');
  assert.equal(host.kernel?.type,'Linux','Missing Linux kernel evidence');
  assert.equal(host.kernel?.release,host.os_release,'Linux kernel release evidence mismatch');
  assert.equal(host.kernel?.tracer_pid,0,'Traced/proot process is not a native release runner');
  return host;
}
