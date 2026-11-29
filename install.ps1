#Requires -Version 5.1
<#
.SYNOPSIS
    Install the KonoLLo/WeClaw-Plus custom build on Windows.
.DESCRIPTION
    Downloads the latest release, verifies its SHA256, and installs it
    atomically to $env:LOCALAPPDATA\weclaw. Keeps the previous binary.
#>

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Repo = "KonoLLo/WeClaw-Plus"
$Binary = "weclaw"
$InstallDir = "$env:LOCALAPPDATA\weclaw"

$Arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    "AMD64" { "amd64" }
    "ARM64" { "arm64" }
    default { throw "Unsupported architecture: $env:PROCESSOR_ARCHITECTURE" }
}
$Filename = "WeClaw-Plus_windows_${Arch}.exe"
Write-Host "Detected: windows/$Arch"

Write-Host "Fetching latest release..."
$Headers = @{ "User-Agent" = "weclaw-installer" }
$Release = Invoke-RestMethod -Headers $Headers -Uri "https://api.github.com/repos/$Repo/releases/latest"
$Version = $Release.tag_name
$Asset = $Release.assets | Where-Object { $_.name -eq $Filename }
$ChecksumAsset = $Release.assets | Where-Object { $_.name -eq "$Filename.sha256" }
if (-not $Asset -or -not $ChecksumAsset) {
    throw "Release $Version does not contain $Filename and its .sha256 file"
}
Write-Host "Latest version: $Version"

if (-not (Test-Path $InstallDir)) {
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
}
$TmpFile = Join-Path $InstallDir ".$Filename.new.$$"
$ChecksumFile = Join-Path $InstallDir ".$Filename.sha256.$$"
$DestPath = Join-Path $InstallDir "$Binary.exe"
$BackupPath = Join-Path $InstallDir "$Binary.exe.bak.$(Get-Date -Format yyyyMMddHHmmss).$$"

try {
    Invoke-WebRequest -Uri $Asset.browser_download_url -OutFile $TmpFile -UseBasicParsing
    Invoke-WebRequest -Uri $ChecksumAsset.browser_download_url -OutFile $ChecksumFile -UseBasicParsing
    $Expected = ((Get-Content -LiteralPath $ChecksumFile -First 1) -split '\s+')[0]
    $Actual = (Get-FileHash -LiteralPath $TmpFile -Algorithm SHA256).Hash
    if ([string]::IsNullOrWhiteSpace($Expected) -or $Actual -ne $Expected) {
        throw "SHA256 mismatch; refusing to install"
    }

    if (Test-Path -LiteralPath $DestPath) {
        Copy-Item -LiteralPath $DestPath -Destination $BackupPath
        [System.IO.File]::Replace($TmpFile, $DestPath, $null)
    } else {
        [System.IO.File]::Move($TmpFile, $DestPath)
    }
} catch {
    Write-Host "Installation failed: $($_.Exception.Message)" -ForegroundColor Red
    exit 1
} finally {
    Remove-Item -LiteralPath $TmpFile, $ChecksumFile -Force -ErrorAction SilentlyContinue
}

Get-ChildItem -LiteralPath $InstallDir -Filter "$Binary.exe.bak.*" -File |
    Sort-Object LastWriteTime -Descending |
    Select-Object -Skip 3 |
    Remove-Item -Force -ErrorAction SilentlyContinue

$UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($UserPath -notlike "*$InstallDir*") {
    [Environment]::SetEnvironmentVariable("Path", "$UserPath;$InstallDir", "User")
    Write-Host ""
    Write-Host "Added $InstallDir to user PATH. Restart your terminal for it to take effect."
}

Write-Host ""
Write-Host "weclaw $Version installed to $DestPath"
if (Test-Path -LiteralPath $BackupPath) {
    Write-Host "Previous binary kept at $BackupPath"
}
Write-Host ""
Write-Host "Get started:"
Write-Host "  weclaw start"
