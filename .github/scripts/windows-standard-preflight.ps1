$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$expected = 'a06f0ad0989f7ddb73964058df08fb7717a4625b'
$actual = git -C candidate rev-parse HEAD
if ($LASTEXITCODE -ne 0 -or $actual -ne $expected) { throw 'Candidate checkout mismatch' }
$tree = git -C candidate rev-parse 'HEAD^{tree}'
if ($LASTEXITCODE -ne 0 -or $tree -ne 'a43c0734300258eaec04b45e35b7f79947a39a3e') {
    throw 'Candidate tree mismatch'
}
Write-Host "Candidate SHA: $actual"
Write-Host "Candidate tree: $tree"
go version
if ($LASTEXITCODE -ne 0) { throw 'Go toolchain not available' }

$suffix = [Guid]::NewGuid().ToString('N').Substring(0, 10)
$name = "mdqa-$suffix"
$volume = [System.IO.Path]::GetPathRoot($env:SystemRoot)
$scratchPath = Join-Path $volume "mandala-qa-$suffix"
$workspace = Join-Path $scratchPath 'work'
$binary = Join-Path $scratchPath 'mandala.exe'
$probe = Join-Path $scratchPath 'probe.ps1'
$capture = Join-Path $scratchPath 'result.json'
$stderrLog = Join-Path $scratchPath 'stderr.log'
$ownerSid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$users = [System.Security.Principal.SecurityIdentifier]::new('S-1-5-32-545')
$account = $null
$process = $null

try {
    New-Item -ItemType Directory -Path $scratchPath | Out-Null
    New-Item -ItemType Directory -Path $workspace | Out-Null
    Push-Location candidate
    try {
        go build -o $binary ./cmd/mandala
        if ($LASTEXITCODE -ne 0) { throw 'Candidate build failed' }
    } finally {
        Pop-Location
    }
    $binaryHash = (Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash
    $password = ConvertTo-SecureString ('Qa!7-' + [Guid]::NewGuid().ToString('N')) -AsPlainText -Force
    $account = New-LocalUser -Name $name -Password $password -Description 'Ephemeral Mandala preflight account'
    $sid = $account.SID.Value
    if (@(Get-LocalGroupMember -SID $users | Where-Object { $_.SID.Value -eq $sid }).Count -eq 0) {
        Add-LocalGroupMember -SID $users -Member $account
    }

    # Grant the standard user access only to this run's fixture and test binary.
    icacls.exe $scratchPath /inheritance:r /grant:r ('*' + $ownerSid + ':(OI)(CI)F') '*S-1-5-18:(OI)(CI)F' ('*' + $sid + ':(OI)(CI)RX') | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not set the scratch directory ACL' }
    icacls.exe $workspace /grant:r ('*' + $sid + ':(OI)(CI)M') | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not set the project workspace ACL' }

    @'
param([string]$ExpectedSid)
$ErrorActionPreference = 'Stop'
try {
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [System.Security.Principal.WindowsPrincipal]::new($identity)
    $admin = [System.Security.Principal.SecurityIdentifier]::new('S-1-5-32-544')
    if ($identity.User.Value -ne $ExpectedSid -or $principal.IsInRole($admin) -or
        @($identity.Groups | Where-Object { $_.Value -eq $admin.Value }).Count -ne 0) {
        throw 'The process does not have the expected standard-user token'
    }

    $binary = Join-Path $PSScriptRoot 'mandala.exe'
    $project = Join-Path $PSScriptRoot 'work\project'
    New-Item -ItemType Directory -Path $project | Out-Null
    $acl = Get-Acl -LiteralPath $project
    if ($acl.GetOwner([System.Security.Principal.SecurityIdentifier]).Value -ne $ExpectedSid) {
        throw 'The standard user does not own the test project'
    }
    $device = [System.IO.DriveInfo]::new([System.IO.Path]::GetPathRoot($project))
    if ($device.DriveType -ne 'Fixed' -or $device.DriveFormat -ne 'NTFS') {
        throw 'The fixture is not on fixed NTFS'
    }

    function Invoke-Mandala([string[]]$CliArgs) {
        $output = & $binary @CliArgs
        if ($LASTEXITCODE -ne 0) { throw "mandala exited $LASTEXITCODE" }
        return $output
    }

    $version = Invoke-Mandala @('--version')
    if ($version -notmatch '^mandala ') { throw 'Unexpected version output' }
    Invoke-Mandala @('--project', $project, 'init', 'Windows standard user preflight') | Out-Null
    Invoke-Mandala @('--project', $project, 'add', 'smoke') | Out-Null
    $state = Invoke-Mandala @('--project', $project, 'show', '--json') | ConvertFrom-Json
    if ($state.schema_version -ne 1 -or $state.goal -ne 'Windows standard user preflight' -or
        @($state.cells | Where-Object { $_.id -eq 'smoke' -and $_.status -eq 'open' }).Count -ne 1) {
        throw 'Unexpected state from the real CLI'
    }
    Invoke-Mandala @('--project', $project, 'clean') | Out-Null
    if (Test-Path -LiteralPath (Join-Path $project '.mandala\state.json')) {
        throw 'State remained after clean'
    }

    [ordered]@{
        standard_user = $true
        fixed_ntfs = $true
        owns_project = $true
        version = $version
        binary_sha256 = (Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash
        operations = @('version', 'init', 'add', 'show', 'clean')
    } | ConvertTo-Json -Compress
    exit 0
} catch {
    [Console]::Error.WriteLine($_.ToString())
    exit 1
}
'@ | Set-Content -LiteralPath $probe -Encoding UTF8

    $credential = [PSCredential]::new(".\$name", $password)
    $powershell = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $probeArguments = @('-NoLogo', '-NoProfile', '-NonInteractive', '-File', ('"' + $probe + '"'), $sid)
    $process = Start-Process -FilePath $powershell -ArgumentList $probeArguments -Credential $credential `
        -UseNewEnvironment -WorkingDirectory $scratchPath -RedirectStandardOutput $capture `
        -RedirectStandardError $stderrLog -PassThru
    if (-not $process.WaitForExit(90000)) { throw 'Standard-user preflight timed out' }
    if ($process.ExitCode -ne 0) {
        Get-Content -LiteralPath $stderrLog | Write-Host
        throw "Standard-user process exited $($process.ExitCode)"
    }

    $result = Get-Content -LiteralPath $capture -Raw | ConvertFrom-Json
    if (-not $result.standard_user -or -not $result.fixed_ntfs -or -not $result.owns_project -or
        $result.binary_sha256 -ne $binaryHash -or ($result.operations -join ',') -ne 'version,init,add,show,clean') {
        throw 'Standard-user evidence did not match the candidate binary and expected operations'
    }
    Write-Host ('WINDOWS_STANDARD_USER_PREFLIGHT ' + ($result | ConvertTo-Json -Compress))
} finally {
    if ($null -ne $process -and -not $process.HasExited) {
        $process.Kill()
        $process.WaitForExit()
    }
    if ($null -ne $account) { Remove-LocalUser -SID $account.SID }
    if (Test-Path -LiteralPath $scratchPath) { Remove-Item -LiteralPath $scratchPath -Recurse -Force }
}
