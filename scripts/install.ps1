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

# Enforce TLS 1.2+ only (disable legacy SSL 3.0 / TLS 1.0 / TLS 1.1 on PS 5.1).
try {
    $tlsProtocols = [Net.SecurityProtocolType]::Tls12
    if ([Enum]::GetNames([Net.SecurityProtocolType]) -contains 'Tls13') {
        $tlsProtocols = $tlsProtocols -bor [Net.SecurityProtocolType]::Tls13
    }
    [Net.ServicePointManager]::SecurityProtocol = $tlsProtocols
} catch {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
}

function Invoke-SafeDownload {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [Parameter(Mandatory = $true)][string]$OutFile
    )
    $parsed = [System.Uri]$Uri
    if ($parsed.Scheme -eq 'file') {
        $localSrc = $parsed.LocalPath
        if (-not (Test-Path -Path $localSrc -PathType Leaf)) {
            throw "Local file not found: $localSrc"
        }
        Copy-Item -Path $localSrc -Destination $OutFile -Force
        return
    }
    if ($parsed.Scheme -ne 'https') {
        throw "Refusing unsupported URL scheme (only https:// and file:// are allowed): $Uri"
    }
    $currentUri = $parsed
    for ($hop = 0; $hop -lt 10; $hop++) {
        $req = [System.Net.HttpWebRequest]::Create($currentUri)
        $req.AllowAutoRedirect = $false
        $req.UserAgent = 'aoci-install-script'
        $resp = $req.GetResponse()
        try {
            $code = [int]$resp.StatusCode
            if ($code -ge 300 -and $code -lt 400) {
                $loc = $resp.Headers['Location']
                if (-not $loc) {
                    throw "Redirect without Location header from $currentUri"
                }
                $nextUri = New-Object System.Uri($currentUri, $loc)
                if ($nextUri.Scheme -ne 'https') {
                    throw "Refusing HTTPS-to-$($nextUri.Scheme) redirect: $nextUri"
                }
                $currentUri = $nextUri
                continue
            }
            $inStream = $resp.GetResponseStream()
            $outStream = [System.IO.File]::Open($OutFile, [System.IO.FileMode]::Create, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
            try {
                $inStream.CopyTo($outStream)
            } finally {
                $outStream.Dispose()
                $inStream.Dispose()
            }
            return
        } finally {
            $resp.Dispose()
        }
    }
    throw "Too many HTTPS redirects while downloading $Uri"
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
    $baseParsed = [System.Uri]$BaseUrl
    if ($baseParsed.Scheme -ne 'https' -and $baseParsed.Scheme -ne 'file') {
        throw "-BaseUrl must use https:// or file://: $BaseUrl"
    }
    $DownloadBase = $BaseUrl.TrimEnd('/')
} else {
    $DownloadBase = "https://github.com/$Repository/releases/download/$Tag"
}

$StageDir = Join-Path ([System.IO.Path]::GetTempPath()) ("aoci-install-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $StageDir -Force | Out-Null
$TempDest = $null

try {
    $SumsPath = Join-Path $StageDir 'SHA256SUMS'
    $ArchivePath = Join-Path $StageDir $Archive

    Write-Host "Downloading $Archive and SHA256SUMS ($Tag)..."
    Invoke-SafeDownload -Uri "$DownloadBase/SHA256SUMS" -OutFile $SumsPath
    Invoke-SafeDownload -Uri "$DownloadBase/$Archive" -OutFile $ArchivePath

    if ($VerifyCosign) {
        $cosignCmd = Get-Command cosign -ErrorAction SilentlyContinue
        if (-not $cosignCmd) {
            throw '-VerifyCosign requested, but cosign was not found on PATH.'
        }
        $SigPath = Join-Path $StageDir 'SHA256SUMS.sigstore.json'
        Invoke-SafeDownload -Uri "$DownloadBase/SHA256SUMS.sigstore.json" -OutFile $SigPath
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

    # Extract only the exact top-level aoci.exe entry via .NET ZipFile to avoid
    # PowerShell 5.1 Expand-Archive Zip Slip hazards.
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $ExtractDir = Join-Path $StageDir 'extract'
    New-Item -ItemType Directory -Path $ExtractDir -Force | Out-Null
    $ExtractedBin = Join-Path $ExtractDir 'aoci.exe'
    $zip = [System.IO.Compression.ZipFile]::OpenRead($ArchivePath)
    try {
        $targetEntry = $null
        foreach ($entry in $zip.Entries) {
            if ($entry.FullName -eq 'aoci.exe') {
                if ($null -ne $targetEntry) {
                    throw "Archive $Archive contained duplicate aoci.exe entries"
                }
                $targetEntry = $entry
            }
        }
        if ($null -eq $targetEntry) {
            throw "Archive $Archive did not contain top-level aoci.exe"
        }
        $inStream = $targetEntry.Open()
        $outStream = [System.IO.File]::Open($ExtractedBin, [System.IO.FileMode]::Create, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
        try {
            $inStream.CopyTo($outStream)
        } finally {
            $outStream.Dispose()
            $inStream.Dispose()
        }
    } finally {
        $zip.Dispose()
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $InstallDir = [System.IO.Path]::GetFullPath($InstallDir)
    $DestPath = Join-Path $InstallDir 'aoci.exe'
    if (Test-Path -Path $DestPath -PathType Container) {
        throw "Destination path is a directory: $DestPath"
    }
    $TempDest = Join-Path $InstallDir (".aoci.install." + [System.Guid]::NewGuid().ToString('N') + ".exe")
    Copy-Item -Path $ExtractedBin -Destination $TempDest -Force
    if (Test-Path -Path $DestPath -PathType Leaf) {
        try {
            [System.IO.File]::Replace($TempDest, $DestPath, $null, $true)
        } catch {
            Move-Item -Path $TempDest -Destination $DestPath -Force
        }
    } else {
        Move-Item -Path $TempDest -Destination $DestPath -Force
    }
    $TempDest = $null

    Write-Host "Installed: $DestPath"
    & $DestPath --version
} finally {
    if ($TempDest -and (Test-Path -Path $TempDest)) {
        Remove-Item -Path $TempDest -Force -ErrorAction SilentlyContinue
    }
    Remove-Item -Path $StageDir -Recurse -Force -ErrorAction SilentlyContinue
}
