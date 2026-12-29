// Synthetic Linux host evidence for publisher tests only. Real smoke reports
// come from collectNativeHost() running on the actual target machine.
export function nativeHostFixture(goos='linux',goarch='amd64') {
  if(goos!=='linux') throw new Error('Windows smoke hosts are out of scope');
  const arm=goarch==='arm64';
  return {
    format_version:1,platform:'linux',arch:arm?'arm64':'x64',os_type:'Linux',
    os_release:arm?'6.8.0-1018-generic':'6.8.0-1018-azure',os_machine:arm?'aarch64':'x86_64',
    executable:{format:'elf',arch:goarch,interpreter:arm?'/lib/ld-linux-aarch64.so.1':'/lib64/ld-linux-x86-64.so.2'},
    kernel:{type:'Linux',release:arm?'6.8.0-1018-generic':'6.8.0-1018-azure',tracer_pid:0},
  };
}
