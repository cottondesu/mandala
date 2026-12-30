[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Binary,
    [Parameter(Mandatory)][string]$Scratch
)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
Set-StrictMode -Version Latest
if ($env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted') {
    throw 'The disposable FAT32 test image requires a GitHub-hosted runner'
}

$image = Join-Path $Scratch 'mandala-test.vhd'
$script = Join-Path $Scratch 'create-volume.txt'
if ($image -match '[^\x20-\x7e]|["]' -or (Test-Path -LiteralPath $image)) {
    throw 'The test requires a new image at a path representable in a DiskPart script'
}

try {
    # DiskPart starts with no focus and each command aborts on failure.
    # Every disk-changing command operates on this newly created image.
    @(
        'create vdisk file="' + $image + '" maximum=64 type=expandable'
        'select vdisk file="' + $image + '"'
        'attach vdisk'
        'create partition primary'
        'format fs=fat32 quick label=MANDALATEST'
        'assign'
    ) | Set-Content -LiteralPath $script -Encoding ascii
    $setup = & diskpart.exe /s $script
    if ($LASTEXITCODE -ne 0) { throw "DiskPart failed: $($setup -join ' ')" }

    $volumes = @(Get-DiskImage -ImagePath $image | Get-Disk | Get-Partition | Get-Volume)
    if ($volumes.Count -ne 1 -or $volumes[0].FileSystem -ne 'FAT32' -or -not $volumes[0].DriveLetter) {
        throw 'The attached test image did not expose a single FAT32 volume'
    }
    $project = Join-Path ('{0}:\' -f $volumes[0].DriveLetter) 'project'
    New-Item -ItemType Directory -Path $project | Out-Null
    $diagnostics = Join-Path $Scratch 'stderr.txt'
    $out = & $Binary --project $project init 'Refused' 2> $diagnostics
    $status = $LASTEXITCODE
    $diagnostic = Get-Content -LiteralPath $diagnostics -Raw
    if ($status -ne 2 -or $out -or $diagnostic -notmatch '^mandala: E_STATE_INVALID: .*its volume is FAT32; only local NTFS is supported\r?\n$') {
        throw "FAT32 init: exit=$status stdout=$out stderr=$diagnostic"
    }
    if (@(Get-ChildItem -LiteralPath $project -Force).Count -ne 0) {
        throw 'Refusal changed the project on the temporary FAT32 volume'
    }
    Write-Output 'FAT32 volume refused with E_STATE_INVALID, no project entries created'
} finally {
    if (Test-Path -LiteralPath $image) {
        if ((Get-DiskImage -ImagePath $image).Attached) {
            Dismount-DiskImage -ImagePath $image | Out-Null
        }
    }
}
