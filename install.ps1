# Callsign one-line installer for Windows (PowerShell).
# Usage: irm https://raw.githubusercontent.com/cofys/Callsign/main/install.ps1 | iex
$ErrorActionPreference = "Stop"

$Repo = "cofys/Callsign"
$InstallDir = if ($env:CALLSIGN_INSTALL_DIR) { $env:CALLSIGN_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "Callsign\bin" }

$Arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    "ARM64" { "arm64" }
    default { "amd64" }
}

$Version = $env:CALLSIGN_VERSION
if (-not $Version) {
    $Release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ "User-Agent" = "callsign-installer" }
    $Version = $Release.tag_name
}

if (-not $Version) {
    throw "Could not determine latest Callsign release version. Build from source with: go install github.com/cofys/callsign/cmd/callsign@latest"
}

$VerNoV = $Version.TrimStart("v")
$Archive = "callsign_${VerNoV}_windows_${Arch}.zip"
$BaseUrl = "https://github.com/$Repo/releases/download/$Version"

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("callsign-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $TmpDir | Out-Null

try {
    $ZipPath = Join-Path $TmpDir $Archive
    $ChecksumsPath = Join-Path $TmpDir "checksums.txt"

    Write-Host "Downloading Callsign $Version (windows/$Arch)..."
    Invoke-WebRequest -Uri "$BaseUrl/$Archive" -OutFile $ZipPath -UseBasicParsing
    Invoke-WebRequest -Uri "$BaseUrl/checksums.txt" -OutFile $ChecksumsPath -UseBasicParsing

    Write-Host "Verifying SHA-256 checksum..."
    $ExpectedLine = Get-Content $ChecksumsPath | Where-Object { $_ -match "\s+$([regex]::Escape($Archive))$" } | Select-Object -First 1
    if (-not $ExpectedLine) {
        throw "Checksum entry for $Archive not found in checksums.txt"
    }
    $ExpectedHash = ($ExpectedLine -split "\s+")[0].ToLower()
    $ActualHash = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash.ToLower()
    if ($ActualHash -ne $ExpectedHash) {
        throw "Checksum mismatch! Expected $ExpectedHash, got $ActualHash"
    }

    Expand-Archive -Path $ZipPath -DestinationPath $TmpDir -Force
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    Copy-Item -Path (Join-Path $TmpDir "callsign.exe") -Destination (Join-Path $InstallDir "callsign.exe") -Force

    # Add InstallDir to current user's PATH if missing
    $UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if (-not ($UserPath -split ";" | Where-Object { $_ -eq $InstallDir })) {
        $NewPath = if ($UserPath) { "$UserPath;$InstallDir" } else { $InstallDir }
        [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
        $env:Path = "$env:Path;$InstallDir"
    }

    Write-Host ""
    Write-Host "✓ Installed Callsign $Version to $InstallDir\callsign.exe" -ForegroundColor Green
    Write-Host "  One-command setup (Run PowerShell as Administrator):"
    Write-Host "    callsign setup"
    Write-Host "  Or run manually:"
    Write-Host "    callsign trust"
    Write-Host "    callsign serve plex=32400 --domain x"
} finally {
    Remove-Item -Path $TmpDir -Recurse -Force -ErrorAction SilentlyContinue
}
