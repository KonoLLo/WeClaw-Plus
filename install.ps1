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
Write-Host "weclaw $Version 已安装到 $DestPath"
if (Test-Path -LiteralPath $BackupPath) {
    Write-Host "上一版程序保留在 $BackupPath"
}
Write-Host ""
Write-Host "下一步都在手机微信里完成（就是扫码登录的那个机器人账号）："
Write-Host "  1) 发送 /帮助        —— 收到命令表就说明链路已通"
Write-Host "  2) 发送 /配置服务商  —— 按提示贴入 API Key，之后才会正常聊天"
Write-Host "     免费额度可选：Google Gemini（aistudio.google.com/apikey）或智谱（open.bigmodel.cn）"
Write-Host "     也可以直接双击 weclaw.exe，窗口会引导你粘贴 Key 并开机前台运行。"
Write-Host "  未配置服务商前，普通聊天不会回复（本地命令仍会回）。"
Write-Host ""
Write-Host "配置文件：$env:USERPROFILE\.weclaw\config.json　日志：$env:USERPROFILE\.weclaw\weclaw.log　API 令牌：$env:USERPROFILE\.weclaw\api_token"
Write-Host "启动：weclaw start　停止：weclaw stop　状态：weclaw status"
