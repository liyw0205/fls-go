# Windows PowerShell 5.1+ or PowerShell 7 on Windows.
[CmdletBinding()]
param(
    [Parameter(Position=0)] [ValidateSet('install','update','uninstall')] [string] $Action = 'install',
    [string] $Version = 'latest',
    [ValidateSet('full','lite')] [string] $Variant,
    [string] $DataDir,
    [string] $Listen,
    [switch] $Local,
    [switch] $System,
    [switch] $Start,
    [switch] $NoStart,
    [switch] $Yes
)

$ErrorActionPreference = 'Stop'
if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) { throw 'Run this installer on Windows.' }
if ($Start -and $NoStart) { throw 'Choose -Start or -NoStart.' }
$hasListen = $PSBoundParameters.ContainsKey('Listen')
if ($Local -and $hasListen) { throw 'Choose -Local or -Listen.' }
if ($Action -ne 'install' -and -not $Yes) { throw 'Use -Yes to confirm update or uninstall.' }
if ($Action -eq 'uninstall' -and ($Local -or $hasListen -or $Start)) { throw 'Uninstall does not accept listen or start options.' }
if ($System -and $DataDir) { throw 'Windows service mode uses its fixed ProgramData directory.' }
if ($System -and $Variant -eq 'lite') { throw 'The Lite package supports user installation only; omit -System.' }
if ($System) {
    $principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
    if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Open PowerShell as Administrator to use -System.' }
}
$arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$target = switch ($arch) { 'AMD64' { 'windows_amd64' } 'ARM64' { 'windows_arm64' } default { throw 'FLS Go supports Windows amd64 and arm64.' } }
$localApp = [Environment]::GetFolderPath('LocalApplicationData')
if ($System) {
    $programFiles = if ($env:ProgramW6432) { $env:ProgramW6432 } else { [Environment]::GetFolderPath('ProgramFiles') }
    $commonApp = [Environment]::GetFolderPath('CommonApplicationData')
    $root = Join-Path $programFiles 'fls-go'
    $defaultData = Join-Path $commonApp 'fls-go'
    $lockRoot = $programFiles
    $managerMode = '--system'
} else {
    $root = Join-Path $localApp 'Programs\fls-go'
    $defaultData = Join-Path $localApp 'fls-go'
    $lockRoot = $localApp
    $managerMode = '--user'
}
$fullExe = Join-Path $root 'current\fls-go.exe'
$liteExe = Join-Path $root 'lite\fls-go.exe'
$fullState = Join-Path $root 'installation.json'
$liteState = Join-Path $root 'lite-installation.json'
$utf8 = New-Object Text.UTF8Encoding($false)

function Assert-AbsolutePath([string] $Path) {
    if ($Path -notmatch '^[a-zA-Z]:\\' -or $Path -match '[\r\n"]') { throw 'Specify an absolute drive path without quotes or newlines.' }
    [IO.Path]::GetFullPath($Path)
}
function Assert-Unlinked([string] $Path) {
    for ($p = $Path; $p; $p = [IO.Path]::GetDirectoryName($p)) {
        $item = Get-Item -LiteralPath $p -Force -ErrorAction SilentlyContinue
        if ($item -and ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw "Linked path is not allowed: $p" }
        if ([IO.Path]::GetPathRoot($p) -eq $p) { break }
    }
}
function Read-ListenAddress([string] $Value) {
    if ($Value -notmatch '^(?<host>\[[0-9a-fA-F:.]+(?:%[a-zA-Z0-9_.~-]+)?\]|[a-zA-Z0-9_.-]*):(?<port>[0-9]{1,5})\z') {
        throw 'Listen must be HOST:PORT with a port from 1 to 65535.'
    }
    $number = [int]$Matches.port
    if ($number -lt 1 -or $number -gt 65535) { throw 'Listen port must be from 1 to 65535.' }
    @{ HostName=$Matches.host; Port=$number }
}
function Read-JsonFile([string] $Path) {
    (Get-Content -Raw -LiteralPath $Path) | ConvertFrom-Json
}
function Get-VersionKey([string] $Tag) {
    if ($Tag -cnotmatch '^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(dev|rc)\.([1-9][0-9]*))?\z') {
        throw 'Expected vMAJOR.MINOR.PATCH or an exact -dev.N/-rc.N tag.'
    }
    [version]::new([int]$Matches[1], [int]$Matches[2], [int]$Matches[3], 0), @{dev=0;rc=1;stable=2}[$(if ($Matches[4]) { $Matches[4] } else { 'stable' })], [int]$Matches[5]
}
function Invoke-Manager([string] $Exe, [string[]] $Arguments, [switch] $AllowFailure) {
    $lines = & $Exe @Arguments
    $code = $LASTEXITCODE
    if ($code -ne 0) {
        if ($AllowFailure) { return $null }
        # Report the verified manager's lifecycle error, not arbitrary service output.
        try { $detail = (($lines -join "`n") | ConvertFrom-Json).error } catch { $detail = $null }
        if ($detail) { throw "Program manager failed (${code}): $detail" }
        throw "Program manager failed (exit $code)."
    }
    ($lines -join "`n") | ConvertFrom-Json
}
function Read-BinaryIdentity([string] $Exe) { Invoke-Manager $Exe @('version','--json') }
function Supports-PersistedListen([string] $Exe) {
    ((& $Exe help | Out-String) -match '--local')
}
function Get-RunningUserProcess {
    if (-not (Test-Path -LiteralPath $pidFile -PathType Leaf)) { return }
    Assert-Unlinked $pidFile
    try {
        $record = Read-JsonFile $pidFile
        $p = Get-Process -Id $record.pid -ErrorAction SilentlyContinue
        if ($p -and $p.Path -ieq $exe -and $p.StartTime.ToUniversalTime().Ticks.ToString() -eq $record.start_ticks) { $p }
    } catch { return }
}
function Stop-User {
    $p = Get-RunningUserProcess
    if ($p) { $p.Kill(); if (-not $p.WaitForExit(15000)) { throw 'The panel did not stop.' } }
    if (Test-Path -LiteralPath $pidFile) { Remove-Item -LiteralPath $pidFile -Force }
}
function Start-User([bool] $Persisted, [string] $Address) {
    # StartInfo passes the argument string directly (not through cmd.exe).
    $pi = New-Object Diagnostics.ProcessStartInfo
    $pi.FileName = $exe
    $pi.UseShellExecute = $false
    $pi.CreateNoWindow = $true
    $pi.WorkingDirectory = Split-Path -Parent $exe
    $pi.EnvironmentVariables.Remove('FLS_GO_LISTEN')
    $pi.Arguments = 'serve --data-dir "' + $resolvedData.TrimEnd('\') + '"'
    if (-not $Persisted) { $pi.Arguments += ' --listen ' + $Address }
    $process = [Diagnostics.Process]::Start($pi)
    try {
        $value = @{pid=$process.Id;start_ticks=$process.StartTime.ToUniversalTime().Ticks.ToString()} | ConvertTo-Json -Compress
        [IO.File]::WriteAllText($pidFile, $value, $utf8)
        $process
    } catch {
        if (-not $process.HasExited) { $process.Kill(); [void]$process.WaitForExit(15000) }
        throw
    }
}
function Set-ListenFile([string] $Value) {
    $temp = Join-Path $resolvedData ('.listen-address.'+[guid]::NewGuid().ToString('N'))
    try {
        [IO.File]::WriteAllText($temp, "$Value`n", $utf8)
        if ([IO.File]::Exists($config)) { [IO.File]::Replace($temp,$config,$null) }
        else { [IO.File]::Move($temp,$config) }
    } finally { if ([IO.File]::Exists($temp)) { [IO.File]::Delete($temp) } }
}
function Wait-Health([string] $Url, $Identity, $Process) {
    $until = [DateTime]::UtcNow.AddSeconds(25)
    do {
        if ($Process -and $Process.HasExited) { throw 'The panel exited before it was ready.' }
        try {
            # Never send the health request through a system proxy or follow redirects.
            $request = [Net.HttpWebRequest]::Create($Url + 'healthz')
            $request.Proxy = $null
            $request.AllowAutoRedirect = $false
            $request.Timeout = 1000
            $request.ReadWriteTimeout = 1000
            $response = $request.GetResponse()
            try {
                if ($response.StatusCode -eq [Net.HttpStatusCode]::OK) {
                    $reader = New-Object IO.StreamReader($response.GetResponseStream())
                    try {
                        $buffer = New-Object char[] 8193
                        $length = $reader.ReadBlock($buffer,0,$buffer.Length)
                        if ($length -lt $buffer.Length) {
                            $health = (-join $buffer[0..($length-1)]) | ConvertFrom-Json
                            if ($health.ok -eq $true -and $health.data.status -ceq 'ok' -and $health.data.version -ceq $Identity.version -and
                                $health.data.commit -ceq $Identity.commit -and $health.data.instance_id -cmatch '^[0-9a-f]{32}$') { return }
                        }
                    } finally { $reader.Dispose() }
                }
            } finally { $response.Dispose() }
        } catch [Net.WebException] { } catch [ArgumentException] { }
        Start-Sleep -Milliseconds 500
    } while ([DateTime]::UtcNow -lt $until)
    throw 'The panel did not pass its health check.'
}
function Download-Release([string] $Url, [string] $File) {
    Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $File -TimeoutSec 120
}
function Acquire-DataLock {
    [IO.Directory]::CreateDirectory($resolvedData) | Out-Null
    $instance = Join-Path $resolvedData 'instance.lock'
    Assert-Unlinked $instance
    $stream = [IO.File]::Open($instance,'OpenOrCreate','ReadWrite','ReadWrite')
    try { $stream.Lock(0,1); $stream }
    catch { $stream.Dispose(); throw 'The panel is still running. Stop it before changing the program.' }
}

if ($DataDir) { $DataDir = Assert-AbsolutePath $DataDir }
if ($hasListen) { [void](Read-ListenAddress $Listen) }
if ($Version -ne 'latest') { [void](Get-VersionKey $Version) }
Assert-Unlinked $root
$work = $null
$backup = $null
$lock = $null
$applied = $false
$listenWritten = $false
$startAttempted = $false
$serviceWasActive = $false
$previousStopped = $false
$retainBackup = $false
$candidate = $null
$startedProcess = $null
try {
    $lockPath = Join-Path $lockRoot '.fls-go-script.lock'
    Assert-Unlinked $lockPath
    $lock = [IO.File]::Open($lockPath, 'OpenOrCreate', 'ReadWrite', 'None')
    $installedVariant = if (Test-Path -LiteralPath $liteExe -PathType Leaf) { 'lite' } elseif (Test-Path -LiteralPath $fullExe -PathType Leaf) { 'full' }
    if ($Variant -and $installedVariant -and $Variant -ne $installedVariant) { throw 'Another variant is installed. Update it or uninstall it before switching.' }
    if (-not $Variant) { $Variant = if ($installedVariant) { $installedVariant } else { 'full' } }
    if ($Action -eq 'install' -and $installedVariant) { throw 'FLS Go is already installed; use update -Yes.' }
    if ($Action -ne 'install' -and -not $installedVariant) { throw 'No FLS Go installation was found for this mode.' }
    $exe, $statePath = if ($Variant -eq 'full') { $fullExe, $fullState } else { $liteExe, $liteState }
    Assert-Unlinked $exe
    Assert-Unlinked $statePath
    $state = if (Test-Path -LiteralPath $statePath -PathType Leaf) { Read-JsonFile $statePath }
    $resolvedData = if ($state) { Assert-AbsolutePath $state.data_dir } elseif ($DataDir) { $DataDir } else { $defaultData }
    if ($DataDir -and $resolvedData -ine $DataDir) { throw 'Use the existing data directory for this installation.' }
    Assert-Unlinked $resolvedData
    if ($resolvedData -ieq [IO.Path]::GetPathRoot($resolvedData) -or $resolvedData -ieq $HOME -or
        ($resolvedData.TrimEnd('\')+'\').StartsWith($root+'\',[StringComparison]::OrdinalIgnoreCase) -or
        ($root+'\').StartsWith($resolvedData.TrimEnd('\')+'\',[StringComparison]::OrdinalIgnoreCase)) { throw 'The program and data need separate directories.' }
    $config = Join-Path $resolvedData 'listen-address'
    $pidFile = Join-Path $resolvedData '.installer-server.json'
    Assert-Unlinked $config
    Assert-Unlinked $pidFile
    $oldPersisted = $false
    $hasConfig = [IO.File]::Exists($config)
    $retainedData = $state -or ([IO.Directory]::Exists($resolvedData) -and [IO.Directory]::EnumerateFileSystemEntries($resolvedData).GetEnumerator().MoveNext())
    $oldListen = if ($hasConfig) { [IO.File]::ReadAllText($config).Trim() } elseif ($Action -eq 'install' -and -not $retainedData) { '0.0.0.0:5700' } else { '127.0.0.1:5700' }
    if ($System -and $installedVariant) {
        $status = Invoke-Manager $exe @('service','status','--json')
        $serviceWasActive = $status.installed -and $status.state -eq 'active'
    } elseif ($installedVariant) { $serviceWasActive = $null -ne (Get-RunningUserProcess) }
    if ($installedVariant) { $oldPersisted = Supports-PersistedListen $exe }

    $work = Join-Path ([IO.Path]::GetTempPath()) ('fls-go-install-'+[guid]::NewGuid().ToString('N'))
    [void][IO.Directory]::CreateDirectory($work)
    if ($Action -eq 'uninstall') {
        if ($Variant -eq 'full') {
            # The active executable cannot remove itself on Windows.
            $candidate = Join-Path $work 'fls-go.exe'
            [IO.File]::Copy($exe,$candidate)
            if (-not $System) { Stop-User }
            [void](Invoke-Manager $candidate @('uninstall',$managerMode,'--no-start','--yes','--json'))
        } else {
            Stop-User
            $dataLock = Acquire-DataLock
            try { [IO.File]::Delete($exe); [IO.File]::Delete($statePath) }
            finally { $dataLock.Dispose() }
            # Never recurse: another variant or unrelated content must survive.
            foreach ($dir in @((Split-Path -Parent $liteExe), $root)) {
                try { [IO.Directory]::Delete($dir, $false) } catch [IO.IOException] { }
            }
        }
        Write-Host "FLS Go removed. Data kept in: $resolvedData"
        return
    }

    if ($Version -eq 'latest') {
        $releaseFile = Join-Path $work 'release.json'
        Download-Release 'https://api.github.com/repos/liyw0205/fls-go/releases/latest' $releaseFile
        $release = Read-JsonFile $releaseFile
        if ($release.draft -ne $false -or $release.prerelease -ne $false -or $release.tag_name -cnotmatch '^v[0-9]+\.[0-9]+\.[0-9]+\z') {
            throw 'No stable release found. Use -Version to select a published tag.'
        }
        $Version = $release.tag_name
    }
    $newKey = Get-VersionKey $Version
    $Version = $Version -creplace '^v',''
    $package = "fls-go_${Version}_${target}"
    if ($Variant -eq 'lite') { $asset = "${package}_lite.exe"; $sums = 'SHA256SUMS-lite' }
    else { $asset = "$package.zip"; $sums = 'SHA256SUMS' }
    $base = "https://github.com/liyw0205/fls-go/releases/download/v$Version"
    $sumPath = Join-Path $work $sums
    $assetPath = Join-Path $work $asset
    Download-Release "$base/$sums" $sumPath
    $sumLines = @(Get-Content -LiteralPath $sumPath | Where-Object { ($_ -split '\s+')[1] -ceq $asset })
    if ($sumLines.Count -ne 1 -or $sumLines[0] -cnotmatch ('^([0-9a-f]{64})\s+'+[regex]::Escape($asset)+'\z')) {
        throw 'The release must list exactly one valid checksum for this package.'
    }
    $expected = $Matches[1]
    Download-Release "$base/$asset" $assetPath
    if ((Get-FileHash -LiteralPath $assetPath -Algorithm SHA256).Hash -ine $expected) { throw 'Download checksum mismatch; nothing installed.' }
    $candidate = Join-Path $work 'fls-go.exe'
    if ($Variant -eq 'full') {
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        $zip = [IO.Compression.ZipFile]::OpenRead($assetPath)
        try {
            $member = @($zip.Entries | Where-Object { $_.FullName -ceq "$package/fls-go.exe" })
            if ($member.Count -ne 1 -or $member[0].Length -le 0 -or $member[0].Length -gt 268435456 -or
                (($member[0].ExternalAttributes -shr 16) -band 0xF000) -eq 0xA000) { throw 'The archive must contain one regular installer executable.' }
            [IO.Compression.ZipFileExtensions]::ExtractToFile($member[0],$candidate)
        } finally { $zip.Dispose() }
    } else { [IO.File]::Copy($assetPath,$candidate) }
    $identity = Read-BinaryIdentity $candidate
    if ($identity.version -cne $Version -or $identity.platform -cne $target -or $identity.commit -cnotmatch '^[0-9a-f]{40}$') {
        throw 'The download does not match the requested version and platform.'
    }
    $persisted = Supports-PersistedListen $candidate
    if ($hasListen) { $address = $Listen }
    elseif ($Local) {
        $baseAddress = if ($env:FLS_GO_LISTEN) { $env:FLS_GO_LISTEN } else { $oldListen }
        $address = '127.0.0.1:' + (Read-ListenAddress $baseAddress).Port
    } elseif ($Action -eq 'install' -and -not $hasConfig -and $env:FLS_GO_LISTEN) { $address = $env:FLS_GO_LISTEN }
    else { $address = $oldListen }
    if ($System -and -not $persisted) {
        if ($hasListen -or ($Local -and $address -ne '127.0.0.1:5700') -or $hasConfig) { throw 'This older release cannot change a Windows service listener. Select a newer release.' }
        $address = '127.0.0.1:5700'
    }
    $endpoint = Read-ListenAddress $address
    $hostName = switch ($endpoint.HostName) { '' { '127.0.0.1' } '0.0.0.0' { '127.0.0.1' } '[::]' { '[::1]' } default { $endpoint.HostName } }
    $url = "http://${hostName}:$($endpoint.Port)/"
    $shouldStart = -not $NoStart -and ($Start -or $serviceWasActive -or ($Action -eq 'install' -and $System))

    if ($Variant -eq 'full') {
        $arguments = @($Action,$managerMode,'--archive',$assetPath,'--checksums',$sumPath,'--no-start','--json')
        if ($Yes) { $arguments += '--yes' }
        if ($DataDir) { $arguments += '--data-dir',$resolvedData }
        [void](Invoke-Manager $candidate ($arguments + '--dry-run'))
    } elseif ($Action -eq 'update') {
        $oldKey = Get-VersionKey (Read-BinaryIdentity $exe).version
        if ($newKey[0] -lt $oldKey[0] -or ($newKey[0] -eq $oldKey[0] -and ($newKey[1] -lt $oldKey[1] -or ($newKey[1] -eq $oldKey[1] -and $newKey[2] -le $oldKey[2])))) {
            throw 'Update needs a newer version of Lite.'
        }
    }
    $backup = Join-Path (Split-Path -Parent $root) ('.fls-go-recovery-'+[guid]::NewGuid().ToString('N'))
    [void][IO.Directory]::CreateDirectory($backup)
    if ($installedVariant) {
        if ($Variant -eq 'full') { Copy-Item -LiteralPath (Split-Path -Parent $exe) -Destination (Join-Path $backup 'current') -Recurse -Force }
        else { [IO.File]::Copy($exe,(Join-Path $backup 'fls-go.exe')) }
    }
    if ($state) { [IO.File]::Copy($statePath,(Join-Path $backup 'state')) }
    if ($serviceWasActive) {
        if ($System) { [void](Invoke-Manager $exe @('service','stop','--json')) } else { Stop-User }
        $previousStopped = $true
    }
    if ($Variant -eq 'full') {
        $result = Invoke-Manager $candidate $arguments
        $applied = $true
        if ($result.data_dir -ine $resolvedData) { throw 'The manager selected an unexpected data directory.' }
    } else {
        $dataLock = Acquire-DataLock
        try {
            [void][IO.Directory]::CreateDirectory((Split-Path -Parent $exe))
            $newImage = Join-Path (Split-Path -Parent $exe) ('.fls-go-'+[guid]::NewGuid().ToString('N')+'.exe')
            [IO.File]::Copy($candidate,$newImage)
            if ([IO.File]::Exists($exe)) { [IO.File]::Replace($newImage,$exe,$null) } else { [IO.File]::Move($newImage,$exe) }
            $applied = $true
            $record = @{data_dir=$resolvedData;version=$Version} | ConvertTo-Json -Compress
            [IO.File]::WriteAllText($statePath,$record,$utf8)
        } finally { $dataLock.Dispose() }
    }
    if (-not $hasConfig -or $Local -or $hasListen) {
        Set-ListenFile $address
        $listenWritten = $true
    }
    if ($shouldStart) {
        $startAttempted = $true
        if ($System) { [void](Invoke-Manager $exe @('service','start','--json')) }
        else { $startedProcess = Start-User $persisted $address }
        Wait-Health $url $identity $startedProcess
        Write-Host "FLS Go is healthy. Open $url"
        Write-Host 'Only allow access from trusted networks.'
    } else {
        $extra = if ($persisted) { '' } else { " --listen '$address'" }
        if ($System) { Write-Host ('Service remains stopped. Start with: & ''{0}'' service start' -f $exe.Replace("'","''")) }
        else { Write-Host ('Service remains stopped. Start with: & ''{0}'' serve --data-dir ''{1}''{2}' -f $exe.Replace("'","''"),$resolvedData.Replace("'","''"),$extra) }
    }
    Write-Host "FLS Go $Version ($Variant) $Action complete. Data: $resolvedData"
    Write-Host "For a new account, read the initial password on this device from: $(Join-Path $resolvedData 'initial-credentials.json')"
} catch {
    $original = $_
    try {
        if ($applied) {
            if ($startAttempted) {
                if ($System) {
                    $status = Invoke-Manager $exe @('service','status','--json')
                    if ($status.state -eq 'active') { [void](Invoke-Manager $exe @('service','stop','--json')) }
                } else { Stop-User }
            }
            if ($Variant -eq 'full' -and $Action -eq 'install') {
                [void](Invoke-Manager $candidate @('uninstall',$managerMode,'--no-start','--yes','--json'))
            } else {
                if ($Variant -eq 'full') {
                    $current = Split-Path -Parent $exe
                    [IO.Directory]::Move($current,(Join-Path $backup 'failed-current'))
                    [IO.Directory]::Move((Join-Path $backup 'current'),$current)
                } elseif ($installedVariant) { [IO.File]::Copy((Join-Path $backup 'fls-go.exe'),$exe,$true) }
                else { [IO.File]::Delete($exe) }
                if ($state) { [IO.File]::Copy((Join-Path $backup 'state'),$statePath,$true) } else { [IO.File]::Delete($statePath) }
            }
            if ($listenWritten) { if ($hasConfig) { Set-ListenFile $oldListen } else { [IO.File]::Delete($config) } }
            Write-Warning 'Previous program/configuration restored. Data was not deleted.'
        }
        if ($previousStopped) {
            if (Test-Path -LiteralPath (Join-Path $root 'journal.json')) { throw 'The program manager has an incomplete operation.' }
            if ($System) { [void](Invoke-Manager $exe @('service','start','--json')) }
            else { [void](Start-User $oldPersisted $oldListen) }
            Write-Warning 'Previous service startup requested.'
        }
    } catch {
        $retainBackup = $true
        Write-Warning "Automatic recovery could not finish. Recovery files, if any: $backup"
    }
    throw $original
} finally {
    if ($lock) { $lock.Dispose() }
    if ($work -and [IO.Directory]::Exists($work)) { Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue }
    if ($backup -and -not $retainBackup -and [IO.Directory]::Exists($backup)) { Remove-Item -LiteralPath $backup -Recurse -Force -ErrorAction SilentlyContinue }
}
