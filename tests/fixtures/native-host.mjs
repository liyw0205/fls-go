// Synthetic observations for gate tests, never a native execution report.
export function nativeHostFixture(goos='linux',goarch='amd64') {
  const windows=goos==='windows';const arm=goarch==='arm64';
  const host={format_version:1,platform:windows?'win32':'linux',arch:arm?'arm64':'x64',os_type:windows?'Windows_NT':'Linux',os_release:windows?'10.0.20348':'6.8.0-1018-azure',os_machine:arm?'aarch64':'x86_64',executable:{format:windows?'pe':'elf',arch:goarch}};
  if(windows)host.windows={caption:'Microsoft Windows Server 2022 Datacenter',version:host.os_release,cpu_arch:[arm?12:9]};
  else {host.executable.interpreter=arm?'/lib/ld-linux-aarch64.so.1':'/lib64/ld-linux-x86-64.so.2';host.kernel={type:'Linux',release:host.os_release,tracer_pid:0};}
  return host;
}
