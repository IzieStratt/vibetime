# Installs the latest vibetime release for this user, no admin needed (Windows):
#   irm https://raw.githubusercontent.com/IzieStratt/vibetime/main/scripts/install.ps1 | iex
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $base = if ($env:VIBETIME_DOWNLOAD_URL) { $env:VIBETIME_DOWNLOAD_URL } else { 'https://github.com/IzieStratt/vibetime/releases/latest/download' }
    $dir = if ($env:VIBETIME_INSTALL_DIR) { $env:VIBETIME_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\vibetime' }
    # PROCESSOR_ARCHITEW6432 is set when a 32-bit shell runs on a 64-bit system.
    $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($cpu) { 'AMD64' { 'amd64' } 'ARM64' { 'arm64' } 'x86' { '386' } default { throw "unsupported processor $cpu" } }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ("vibetime-" + [Guid]::NewGuid())
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile "$tmp\checksums.txt"
        $line = Get-Content "$tmp\checksums.txt" | Where-Object { $_ -match "  vibetime_.*_windows_$arch\.zip$" } | Select-Object -First 1
        if (-not $line) { throw "no release for windows $arch" }
        $want, $file = $line -split '\s+', 2
        Invoke-WebRequest -UseBasicParsing "$base/$file" -OutFile "$tmp\$file"
        if ((Get-FileHash -Algorithm SHA256 "$tmp\$file").Hash -ne $want) { throw "checksum mismatch for $file, nothing installed" }
        Expand-Archive "$tmp\$file" -DestinationPath "$tmp\out"

        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $exe = Join-Path $dir 'vibetime.exe'
        # A running exe can't be overwritten on Windows, but it can be renamed.
        if (Test-Path $exe) {
            Remove-Item "$exe.old" -Force -ErrorAction SilentlyContinue
            Move-Item $exe "$exe.old" -Force
        }
        Copy-Item "$tmp\out\vibetime.exe" $exe
    } finally {
        Remove-Item -Recurse -Force $tmp
    }

    # Hooks call "vibetime" by name, so it has to be on PATH.
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (($userPath -split ';') -notcontains $dir) {
        [Environment]::SetEnvironmentVariable('Path', (($userPath, $dir | Where-Object { $_ }) -join ';'), 'User')
    }
    if (($env:Path -split ';') -notcontains $dir) { $env:Path += ";$dir" }

    Write-Host "installed $(& $exe version) to $exe"
    & $exe init -h *> $null
    if ($LASTEXITCODE -eq 0) { & $exe init } else {
        & $exe service install
        Write-Host "next: add the plugin for your AI tool, see the README"
    }
}
