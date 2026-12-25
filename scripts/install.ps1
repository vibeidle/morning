# Install morning on Windows (amd64).
# Default install:
#   irm https://github.com/vibeidle/morning/releases/latest/download/install.ps1 | iex
# Custom install directory:
#   & ([scriptblock]::Create((irm https://github.com/vibeidle/morning/releases/latest/download/install.ps1))) -Dir 'C:\Tools\morning'
param(
    [string]$Dir = ''
)

$prevErrorActionPreference = $ErrorActionPreference
$prevProgressPreference = $ProgressPreference

try {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    if ([Environment]::Is64BitOperatingSystem -eq $false) {
        throw 'morning requires 64-bit Windows (amd64).'
    }

    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    } catch {
    }

    $baseUrl = if ($env:MORNING_DOWNLOAD_URL) {
        $env:MORNING_DOWNLOAD_URL.TrimEnd('/')
    } else {
        'https://github.com/vibeidle/morning/releases/latest/download'
    }

    $targetDir = if ($Dir) {
        $Dir.Trim().TrimEnd('\', '/')
    } else {
        Join-Path $env:LOCALAPPDATA 'Programs\morning'
    }

    $assetName = 'morning_windows_amd64.exe'
    $tmpDir = Join-Path ([IO.Path]::GetTempPath()) ('morning-install-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null

    try {
        $sumsPath = Join-Path $tmpDir 'SHA256SUMS'
        $tmpExe = Join-Path $tmpDir $assetName

        Write-Host "Downloading $assetName..."
        Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/SHA256SUMS" -OutFile $sumsPath
        Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/$assetName" -OutFile $tmpExe

        # SHA-256 checks download integrity against release checksums;
        # in-app and CLI updates verify Ed25519 signatures.
        $expectedHash = $null
        foreach ($line in Get-Content -LiteralPath $sumsPath) {
            if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(\S+)\s*$') {
                if ($Matches[2] -eq $assetName) {
                    $expectedHash = $Matches[1].ToLowerInvariant()
                    break
                }
            }
        }
        if (-not $expectedHash) {
            throw "Could not find SHA-256 entry for $assetName in SHA256SUMS."
        }

        $actualHash = (Get-FileHash -LiteralPath $tmpExe -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA-256 verification failed for $assetName (expected $expectedHash, got $actualHash)."
        }

        Write-Host "Installing morning to $targetDir..."
        $p = Start-Process -FilePath $tmpExe -ArgumentList @('__install', '--dir', "`"$targetDir`"") -Wait -PassThru
        if ($p.ExitCode -ne 0) {
            throw "morning __install failed with exit code $($p.ExitCode)."
        }

        Write-Host "Installed morning to $targetDir"
        Write-Host 'Open a new terminal to run "morning" on PATH.'
        if (Get-Process -Name 'morning' -ErrorAction SilentlyContinue) {
            Write-Host 'morning is currently running; restart it to use the updated version.'
        }
    } finally {
        Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
} finally {
    $ErrorActionPreference = $prevErrorActionPreference
    $ProgressPreference = $prevProgressPreference
}
