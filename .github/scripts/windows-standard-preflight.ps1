#Requires -Version 5.1
<#
.SYNOPSIS
Proves that the Mandala binary built from this checkout serves a standard local user.
.DESCRIPTION
Scope: the Windows runners of the "test" job (runner.os == 'Windows'), once per
matrix Go version (1.26.x and 1.27.x).

The trust checks of the integrated safety design require that a project, its
state directory and its state are owned by the user who runs mandala, and that no
other untrusted principal can update them. The hosted runner executes this job as
an administrator, so a project created here would prove nothing about the standard
users the design protects. This script builds the real binary from the job checkout
(nothing is checked out at a fixed revision), creates a temporary standard local
user (a real account, not an administrator with lowered privileges), grants that
user a protected scratch directory owned by BUILTIN\Administrators, and runs a
probe as that user.

The probe proves its own token, owns the project it creates, and drives the real
binary on that project: --version, init, add, show --json and clean. It also proves
the two Windows refusals of the design: selecting a project from the working
directory, and a relative --project, are refused with E_STATE_INVALID, and clean
keeps an empty state directory. The binary hash the probe reports must equal the
hash of the binary built here. The account and the scratch directory are removed
afterwards, also when the probe fails.
#>
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$workspace = if ($env:GITHUB_WORKSPACE) { $env:GITHUB_WORKSPACE } else { (Get-Location).Path }
Set-Location -LiteralPath $workspace
go version
if ($LASTEXITCODE -ne 0) { throw 'Go toolchain not available' }

$suffix = [Guid]::NewGuid().ToString('N').Substring(0, 10)
$name = "mdqa-$suffix"
$volume = [System.IO.Path]::GetPathRoot($env:SystemRoot)
$scratchPath = Join-Path $volume "mandala-qa-$suffix"
$binary = Join-Path $scratchPath 'mandala.exe'
$probe = Join-Path $scratchPath 'probe.ps1'
$capture = Join-Path $scratchPath 'result.json'
$stderrLog = Join-Path $scratchPath 'stderr.log'
$administrators = [System.Security.Principal.SecurityIdentifier]::new('S-1-5-32-544')
$users = [System.Security.Principal.SecurityIdentifier]::new('S-1-5-32-545')
$account = $null
$process = $null

try {
    New-Item -ItemType Directory -Path $scratchPath | Out-Null
    go build -o $binary ./cmd/mandala
    if ($LASTEXITCODE -ne 0) { throw 'Build of the job checkout failed' }
    $binaryHash = (Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash

    $password = ConvertTo-SecureString ('Qa!7-' + [Guid]::NewGuid().ToString('N')) -AsPlainText -Force
    $account = New-LocalUser -Name $name -Password $password -Description 'Ephemeral Mandala preflight account'
    $sid = $account.SID.Value
    if (@(Get-LocalGroupMember -SID $administrators | Where-Object { $_.SID.Value -eq $sid }).Count -ne 0) {
        throw 'The preflight account is a member of Administrators'
    }
    if (@(Get-LocalGroupMember -SID $users | Where-Object { $_.SID.Value -eq $sid }).Count -eq 0) {
        Add-LocalGroupMember -SID $users -Member $account
    }

    # A protected directory for this run's fixture and binary: only SYSTEM,
    # Administrators and the standard user hold rights, and the owner is the
    # Administrators group, so every directory between the project and the drive
    # anchor is owned by a trusted principal and grants no untrusted principal
    # an update right. The standard user creates the project below it and so
    # owns it, as a standard user's own project must be owned.
    icacls.exe $scratchPath /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' ('*' + $sid + ':(OI)(CI)M') | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not protect the scratch directory' }
    icacls.exe $scratchPath /setowner '*S-1-5-32-544' | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not make Administrators the owner of the scratch directory' }
    $scratchOwner = (Get-Acl -LiteralPath $scratchPath).GetOwner([System.Security.Principal.SecurityIdentifier]).Value
    if ($scratchOwner -ne $administrators.Value) { throw "The scratch directory is owned by $scratchOwner" }

    @'
param([string]$ExpectedSid)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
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
    New-Item -ItemType Directory -Path $project -Force | Out-Null
    $acl = Get-Acl -LiteralPath $project
    $trusted = @($ExpectedSid, 'S-1-5-18', 'S-1-5-32-544')
    $principals = @($acl.GetOwner([System.Security.Principal.SecurityIdentifier]).Value) + @(
        $acl.Access | ForEach-Object { $_.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value })
    if (@($principals | Where-Object { $trusted -notcontains $_ }).Count -ne 0) {
        throw "The test project names an untrusted principal: $($principals -join ', ')"
    }
    if ($acl.GetOwner([System.Security.Principal.SecurityIdentifier]).Value -ne $ExpectedSid) {
        throw 'The standard user does not own the test project'
    }
    $device = [System.IO.DriveInfo]::new([System.IO.Path]::GetPathRoot($project))
    if ($device.DriveType -ne 'Fixed' -or $device.DriveFormat -ne 'NTFS') {
        throw 'The fixture is not on fixed NTFS'
    }

    function Invoke-Mandala([string]$WorkingDirectory, [string[]]$CliArgs) {
        $start = [System.Diagnostics.ProcessStartInfo]::new()
        $start.FileName = $binary
        $start.Arguments = ($CliArgs | ForEach-Object { '"' + $_ + '"' }) -join ' '
        $start.WorkingDirectory = $WorkingDirectory
        $start.UseShellExecute = $false
        $start.CreateNoWindow = $true
        $start.RedirectStandardOutput = $true
        $start.RedirectStandardError = $true
        $child = [System.Diagnostics.Process]::Start($start)
        $stderr = $child.StandardError.ReadToEndAsync()
        $stdout = $child.StandardOutput.ReadToEnd()
        $child.WaitForExit()
        return [pscustomobject]@{ ExitCode = $child.ExitCode; Stdout = $stdout; Stderr = $stderr.Result }
    }

    function Invoke-Control([string]$WorkingDirectory, [string[]]$CliArgs) {
        $result = Invoke-Mandala $WorkingDirectory $CliArgs
        if ($result.ExitCode -ne 0 -or $result.Stderr -ne '') {
            throw "mandala $($CliArgs -join ' ') exited $($result.ExitCode): $($result.Stderr.Trim())"
        }
        return $result.Stdout
    }

    function Invoke-Refusal([string]$WorkingDirectory, [string[]]$CliArgs, [string]$Diagnostic) {
        $result = Invoke-Mandala $WorkingDirectory $CliArgs
        if ($result.ExitCode -ne 2 -or $result.Stdout -ne '' -or $result.Stderr.Trim() -ne $Diagnostic) {
            throw "mandala $($CliArgs -join ' ') did not refuse as expected (exit $($result.ExitCode)): $($result.Stderr.Trim())"
        }
    }

    $scratch = $PSScriptRoot
    $version = Invoke-Control $scratch @('--version')
    if ($version -notmatch '^mandala ') { throw 'Unexpected version output' }
    $goal = 'Windows standard user preflight'
    Invoke-Control $scratch @('--project', $project, 'init', $goal) | Out-Null
    Invoke-Control $scratch @('--project', $project, 'add', 'smoke') | Out-Null
    $state = Invoke-Control $scratch @('--project', $project, 'show', '--json') | ConvertFrom-Json
    if ($state.schema_version -ne 1 -or $state.goal -ne $goal -or
        @($state.cells | Where-Object { $_.id -eq 'smoke' -and $_.status -eq 'open' }).Count -ne 1) {
        throw 'Unexpected state from the real CLI'
    }
    Invoke-Control $scratch @('--project', $project, 'clean') | Out-Null
    $boundary = Join-Path $project '.mandala'
    if (Test-Path -LiteralPath (Join-Path $boundary 'state.json')) {
        throw 'State remained after clean'
    }
    if (-not (Test-Path -LiteralPath $boundary) -or @(Get-ChildItem -LiteralPath $boundary -Force).Count -ne 0) {
        throw 'Clean did not leave an empty state directory'
    }

    $drivePath = 'C:\path\to\project'
    Invoke-Refusal $project @('status') ('mandala: E_STATE_INVALID: selecting a project from the working directory is not supported on Windows; pass --project ' + $drivePath)
    # The diagnostic quotes the relative path the way Go's %q does: every
    # backslash is doubled.
    Invoke-Refusal $scratch @('--project', 'work\project', 'status') ('mandala: E_STATE_INVALID: --project "work\\project" must be a fully qualified local drive path such as ' + $drivePath + ' on Windows')
    if (@(Get-ChildItem -LiteralPath (Join-Path $scratch 'work') -Force).Count -ne 1) {
        throw 'A refused selection created something below the workspace'
    }

    [ordered]@{
        standard_user = $true
        fixed_ntfs = $true
        owns_project = $true
        boundary_kept = $true
        version = $version
        binary_sha256 = (Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash
        operations = @('version', 'init', 'add', 'show', 'clean')
        refusals = @('working_directory', 'relative_project')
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
        -not $result.boundary_kept -or $result.binary_sha256 -ne $binaryHash -or
        ($result.operations -join ',') -ne 'version,init,add,show,clean' -or
        ($result.refusals -join ',') -ne 'working_directory,relative_project') {
        throw 'Standard-user evidence did not match the built binary and the expected operations and refusals'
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
