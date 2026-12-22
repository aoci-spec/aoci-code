<#
.SYNOPSIS
Verified AOCI-CODE release installer for Windows (amd64 / arm64).

.DESCRIPTION
Downloads the matching Windows release zip and SHA256SUMS from
https://github.com/aoci-spec/aoci-code/releases, verifies the archive SHA-256
fail-closed before extraction (and optionally verifies SHA256SUMS.sigstore.json
via cosign when -VerifyCosign is specified), then installs aoci.exe into
InstallDir (default: $env:LOCALAPPDATA\aoci\bin).
#>
[CmdletBinding()]
param(
    [string]$Version = $env:AOCI_VERSION,
    [string]$InstallDir = $env:AOCI_INSTALL_DIR,
    [switch]$VerifyCosign,
    [string]$BaseUrl = $env:AOCI_RELEASE_BASE_URL
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$Repository = 'aoci-spec/aoci-code'
$OidcIssuer = 'https://token.actions.githubusercontent.com'

if (-not $InstallDir) {
    $InstallDir = Join-Path $env:LOCALAPPDATA 'aoci\bin'
}

# Ensure TLS 1.2 on Windows PowerShell 5.1.
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
}

function Get-TargetArch {
    $arch = $env:PROCESSOR_ARCHITECTURE
    if ($env:PROCESSOR_ARCHITEW6432) {
        $arch = $env:PROCESSOR_ARCHITEW6432
    }
    switch ($arch.ToUpperInvariant()) {
        'AMD64' { return 'amd64' }
        'ARM64' { return 'arm64' }
        default { throw "Unsupported Windows architecture: $arch" }
    }
}

function Resolve-LatestTag {
    $apiUrl = "https://api.github.com/repos/$Repository/releases/latest"
    $headers = @{ 'User-Agent' = 'aoci-install-script' }
    $resp = Invoke-RestMethod -Uri $apiUrl -Headers $headers
    if (-not $resp.tag_name) {
        throw "Could not determine latest release tag from $apiUrl"
    }
    return [string]$resp.tag_name
}

$Arch = Get-TargetArch

if (-not $Version) {
    if ($BaseUrl) {
        throw '-Version is required when -BaseUrl is specified.'
    }
    $Version = Resolve-LatestTag
}

if ($Version.StartsWith('v')) {
    $Tag = $Version
    $NumVersion = $Version.Substring(1)
} else {
    $Tag = "v$Version"
    $NumVersion = $Version
}

if ($NumVersion -notmatch '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$') {
    throw "Invalid release version: $Version"
}

$Archive = "aoci_${NumVersion}_windows_${Arch}.zip"
if ($BaseUrl) {
    $DownloadBase = $BaseUrl.TrimEnd('/')
} else {
    $DownloadBase = "https://github.com/$Repository/releases/download/$Tag"
}

$StageDir = Join-Path ([System.IO.Path]::GetTempPath()) ("aoci-install-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $StageDir -Force | Out-Null

try {
    $SumsPath = Join-Path $StageDir 'SHA256SUMS'
    $ArchivePath = Join-Path $StageDir $Archive

    Write-Host "Downloading $Archive and SHA256SUMS ($Tag)..."
    Invoke-WebRequest -Uri "$DownloadBase/SHA256SUMS" -OutFile $SumsPath -UseBasicParsing
    Invoke-WebRequest -Uri "$DownloadBase/$Archive" -OutFile $ArchivePath -UseBasicParsing

    if ($VerifyCosign) {
        $cosignCmd = Get-Command cosign -ErrorAction SilentlyContinue
        if (-not $cosignCmd) {
            throw '-VerifyCosign requested, but cosign was not found on PATH.'
        }
        $SigPath = Join-Path $StageDir 'SHA256SUMS.sigstore.json'
        Invoke-WebRequest -Uri "$DownloadBase/SHA256SUMS.sigstore.json" -OutFile $SigPath -UseBasicParsing
        $CertIdentity = "https://github.com/$Repository/.github/workflows/release.yml@refs/tags/$Tag"
        & $cosignCmd.Source verify-blob `
            --bundle $SigPath `
            --certificate-identity $CertIdentity `
            --certificate-oidc-issuer $OidcIssuer `
            $SumsPath
        if ($LASTEXITCODE -ne 0) {
            throw "cosign verify-blob failed with exit code $LASTEXITCODE"
        }
    }

    $Pattern = '  ' + [regex]::Escape($Archive) + '$'
    $Matches = @(Select-String -Path $SumsPath -Pattern $Pattern)
    if ($Matches.Count -ne 1) {
        throw "Expected exactly one SHA256SUMS entry for $Archive, found $($Matches.Count)"
    }
    $ExpectedSha = (($Matches[0].Line.Trim() -split '\s+')[0]).ToLowerInvariant()
    $ActualSha = (Get-FileHash -Algorithm SHA256 -Path $ArchivePath).Hash.ToLowerInvariant()
    if (-not $ExpectedSha -or $ActualSha -ne $ExpectedSha) {
        throw "SHA-256 mismatch for ${Archive}: expected $ExpectedSha, actual $ActualSha"
    }
    Write-Host "Verified SHA-256: $ActualSha"

    $ExtractDir = Join-Path $StageDir 'extract'
    Expand-Archive -Path $ArchivePath -DestinationPath $ExtractDir -Force

    $ExtractedBin = Join-Path $ExtractDir 'aoci.exe'
    if (-not (Test-Path -Path $ExtractedBin -PathType Leaf)) {
        throw "Archive $Archive did not contain aoci.exe"
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $DestPath = Join-Path $InstallDir 'aoci.exe'
    $TempDest = Join-Path $InstallDir (".aoci.install." + [System.Guid]::NewGuid().ToString('N') + ".exe")
    Copy-Item -Path $ExtractedBin -Destination $TempDest -Force
    Move-Item -Path $TempDest -Destination $DestPath -Force

    Write-Host "Installed: $DestPath"
    & $DestPath --version
} finally {
    Remove-Item -Path $StageDir -Recurse -Force -ErrorAction SilentlyContinue
}
