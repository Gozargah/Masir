# Installs or updates the masir command line for the current Windows user: no admin prompt,
# and no system service (that is `masir daemon enable`).
#
#   powershell -c "irm <address of this file> | iex"
#   iex "& {$(irm <address of this file>)} -Version 1.2.3"     a version of your choice
#
#   MASIR_INSTALL   the folder for masir and its geo data (default %LOCALAPPDATA%\masir)
#
# Keep this file ASCII: Windows PowerShell 5.1 reads a script without a mark as ANSI.
param(
  [string]$Version = "latest"
)

# Everything runs in a scope of its own, so that through iex nothing of it stays in the
# person's session. Nothing calls exit there either, which would close their window.
& {
  param([string]$Version, [bool]$FromFile)
  $ErrorActionPreference = 'Stop'

  # MASIR_INSTALL_BASE_URL is for tests of this script, which serve a release of their own.
  $releases = 'https://github.com/Gozargah/Masir/releases'
  if ($env:MASIR_INSTALL_BASE_URL) { $releases = $env:MASIR_INSTALL_BASE_URL }
  # The minisign public keys a release may be signed with (MASIR_UPDATE_PUBKEY).
  $keys = @('RWTZsqFUrG9b8HKgjHcKrTYW7ISgHH8oJT5NeKxSunKPaiRD8M/gT1rI')

  function Get-File([string]$Url, [string]$Path, [string]$Missing) {
    $client = New-Object System.Net.WebClient
    try {
      $client.Headers.Add('User-Agent', 'masir-installer')
      $client.DownloadFile($Url, $Path)
    } catch {
      $cause = $_.Exception
      while ($cause) {
        if ($cause -is [IO.FileNotFoundException] -or $cause -is [IO.DirectoryNotFoundException]) { throw $Missing }
        if ($cause -is [Net.WebException] -and $cause.Response -and [int]$cause.Response.StatusCode -eq 404) { throw $Missing }
        $cause = $cause.InnerException
      }
      throw "couldn't download ${Url}: $($_.Exception.GetBaseException().Message)"
    } finally {
      $client.Dispose()
    }
  }

  function Get-Sha256([string]$Path) {
    $sha = [Security.Cryptography.SHA256]::Create()
    $stream = [IO.File]::OpenRead($Path)
    try {
      ([BitConverter]::ToString($sha.ComputeHash($stream)) -replace '-', '').ToLowerInvariant()
    } finally {
      $stream.Dispose()
      $sha.Dispose()
    }
  }

  function Test-Native([string]$Command, [string[]]$Arguments) {
    # Windows PowerShell stops on a program's stderr when errors are set to stop.
    $ErrorActionPreference = 'Continue'
    try {
      & $Command @Arguments *> $null
      return $LASTEXITCODE -eq 0
    } catch {
      return $false
    }
  }

  function Get-PathDirs([string]$List) {
    foreach ($entry in ($List -split ';')) {
      $entry = [Environment]::ExpandEnvironmentVariables($entry.Trim().Trim('"')).TrimEnd('\')
      if ($entry) { $entry }
    }
  }

  # The first masir.exe that a PATH reaches: this window's, then the saved ones.
  function Find-Masir {
    $lists = $env:Path, [Environment]::GetEnvironmentVariable('Path', 'User'), [Environment]::GetEnvironmentVariable('Path', 'Machine')
    foreach ($list in $lists) {
      foreach ($entry in (Get-PathDirs $list)) {
        try {
          $candidate = [IO.Path]::Combine($entry, 'masir.exe')
          if ([IO.File]::Exists($candidate)) { return $candidate }
        } catch {}
      }
    }
  }

  # Written straight to the registry: setx cuts a long PATH off, and .NET's own call
  # would save every %VARIABLE% in it expanded.
  function Add-UserPath([string]$Dir) {
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
      $current = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
      if (@(Get-PathDirs $current) -contains $Dir) { return $false }
      $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
      if ($key.GetValueNames() -contains 'Path') { $kind = $key.GetValueKind('Path') }
      $next = $current.TrimEnd(';')
      if ($next) { $next += ';' }
      $key.SetValue('Path', $next + $Dir, $kind)
    } finally {
      $key.Close()
    }
    # Setting any user variable through .NET tells Windows that the environment changed,
    # so a terminal opened from now on sees the new PATH.
    [Environment]::SetEnvironmentVariable('MASIR_INSTALL_CHANGED', '1', 'User')
    [Environment]::SetEnvironmentVariable('MASIR_INSTALL_CHANGED', $null, 'User')
    return $true
  }

  try {
    if ($env:OS -ne 'Windows_NT') {
      throw "this script is for Windows; on macOS, Linux and FreeBSD use install.sh (see the README)"
    }
    # Windows PowerShell 5.1 doesn't offer TLS 1.2 everywhere by itself.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    if ($releases -notmatch '^(https://|file://|http://(127\.0\.0\.1|localhost)[:/])') {
      throw "MASIR_INSTALL_BASE_URL has to be an https address"
    }

    # The registry names the machine's processor; the variable, under emulation, doesn't.
    $cpu = $null
    try { $cpu = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment').PROCESSOR_ARCHITECTURE } catch {}
    if (-not $cpu) { $cpu = $env:PROCESSOR_ARCHITECTURE }
    if ($cpu -eq 'AMD64') { $arch = 'amd64' }
    elseif ($cpu -eq 'ARM64') { $arch = 'arm64' }
    else { throw "there's no masir for Windows on '$cpu', only for x86-64 and ARM64" }

    $requested = $Version
    if ($requested -eq 'latest') { $requested = '' }
    $number = $requested -replace '^v', ''
    if ($requested -and $number -notmatch '^\d[A-Za-z0-9.+-]*$') {
      throw "not a version: $requested (give one such as v1.2.3)"
    }

    $dir = $env:MASIR_INSTALL
    if (-not $dir) {
      if (-not $env:LOCALAPPDATA) { throw "LOCALAPPDATA isn't set, so there is nowhere to install to" }
      $dir = Join-Path $env:LOCALAPPDATA 'masir'
    }
    $dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($dir).TrimEnd('\', '/')
    $exe = Join-Path $dir 'masir.exe'

    # The desktop app puts its own resources\bin folder on the PATH.
    $found = Find-Masir
    if (-not [IO.File]::Exists($exe) -and $found -and $found -match '[\\/]resources[\\/]bin[\\/]masir\.exe$') {
      Write-Host "The Masir desktop app provides masir ($found), so nothing was installed."
      Write-Host "Update the app to update it."
      return
    }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('masir-install-' + [guid]::NewGuid().ToString('N'))
    $null = [IO.Directory]::CreateDirectory($tmp)
    $stage = $null
    try {
      if (-not $number) {
        $latest = Join-Path $tmp 'latest.txt'
        Get-File "$releases/latest/download/checksums.txt" $latest "no release found at $releases"
        $pattern = "^[0-9a-f]{64}  masir-cli-windows-(\d[A-Za-z0-9.+-]*)-$arch\.zip$"
        foreach ($line in (Get-Content -LiteralPath $latest)) {
          if ($line -match $pattern) { $number = $Matches[1]; break }
        }
        if (-not $number) { throw "the latest release has no masir for windows-$arch" }
      }
      $base = "$releases/download/v$number"
      $asset = "masir-cli-windows-$number-$arch.zip"
      $list = Join-Path $tmp 'checksums.txt'
      Get-File "$base/checksums.txt" $list "there's no release v$number at $releases"
      $want = $null
      foreach ($line in (Get-Content -LiteralPath $list)) {
        $fields = -split $line
        if ($fields.Count -eq 2 -and $fields[1] -ceq $asset) { $want = $fields[0]; break }
      }
      if ($want -notmatch '^[0-9a-f]{64}$') { throw "release v$number has no $asset" }

      $signed = $false
      $minisign = Get-Command minisign -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
      if ($minisign) {
        $signature = "$list.minisig"
        Get-File "$base/checksums.txt.minisig" $signature "release v$number isn't signed (no checksums.txt.minisig): not installing it"
        foreach ($key in $keys) {
          if (Test-Native $minisign.Source @('-V', '-P', $key, '-m', $list, '-x', $signature)) { $signed = $true; break }
        }
        if (-not $signed) { throw "the signature of release v$number doesn't match masir's key: not installing it" }
      }

      Write-Host "Downloading masir v$number for windows-$arch"
      $archive = Join-Path $tmp $asset
      Get-File "$base/$asset" $archive "release v$number has no $asset"
      $got = Get-Sha256 $archive
      if ($got -ne $want) { throw "checksum mismatch for ${asset}: expected $want, got $got. Nothing was installed" }
      if ($signed) {
        Write-Host "Verified the release's signature and the download's SHA-256." -ForegroundColor DarkGray
      } else {
        Write-Host "Checked the SHA-256 only, not the release's signature: minisign isn't installed." -ForegroundColor DarkGray
      }

      # Everything is unpacked beside its final place, so that each file is put there whole.
      $null = [IO.Directory]::CreateDirectory($dir)
      $stage = Join-Path $dir ('.install-' + [guid]::NewGuid().ToString('N'))
      Add-Type -AssemblyName System.IO.Compression.FileSystem
      [IO.Compression.ZipFile]::ExtractToDirectory($archive, $stage)
      $geo = 'geoip.dat', 'geosite.dat'
      foreach ($name in @('masir.exe') + $geo) {
        if (-not [IO.File]::Exists((Join-Path $stage $name))) { throw "$asset has no $name" }
      }
      if (-not (Test-Native (Join-Path $stage 'masir.exe') @('--version'))) {
        throw "the downloaded masir doesn't run on this system. Nothing was installed"
      }

      # Geo files that aren't the ones masir put there are the person's own data.
      $keepGeo = $false
      if ($geo | Where-Object { [IO.File]::Exists((Join-Path $dir $_)) }) {
        try {
          $record = Get-Content -LiteralPath (Join-Path $dir 'installed-geo.json') -Raw | ConvertFrom-Json
          foreach ($name in $geo) {
            if ((Get-Sha256 (Join-Path $dir $name)) -ne $record.files.$name.sha256) { $keepGeo = $true }
          }
        } catch {
          $keepGeo = $true
        }
      }

      $replaced = [IO.File]::Exists($exe)
      # What an earlier update set aside can go now, unless it is still running.
      Get-ChildItem -LiteralPath $dir -File |
        Where-Object { $_.Name -match '^(masir\.exe|geoip\.dat|geosite\.dat|installed-geo\.json|LICENSE|THIRD_PARTY_NOTICES\.txt)(\.[0-9a-f]{32})?\.old$' } |
        Remove-Item -Force -ErrorAction SilentlyContinue

      $moved = New-Object Collections.ArrayList
      try {
        # masir.exe goes last: it is what says the install is there.
        foreach ($name in 'LICENSE', 'THIRD_PARTY_NOTICES.txt', 'geoip.dat', 'geosite.dat', 'installed-geo.json', 'masir.exe') {
          $from = Join-Path $stage $name
          if (-not [IO.File]::Exists($from)) { continue }
          $to = Join-Path $dir $name
          if ($keepGeo -and ($name -eq 'installed-geo.json' -or ($geo -contains $name -and [IO.File]::Exists($to)))) { continue }
          $old = $null
          if ([IO.File]::Exists($to)) {
            # A running masir.exe can't be overwritten, but it can be renamed.
            $old = "$to.old"
            if ([IO.File]::Exists($old)) { $old = "$to.$([guid]::NewGuid().ToString('N')).old" }
            [IO.File]::Move($to, $old)
          }
          $null = $moved.Add(@($to, $old))
          [IO.File]::Move($from, $to)
        }
      } catch {
        $cause = $_.Exception.GetBaseException().Message
        for ($i = $moved.Count - 1; $i -ge 0; $i--) {
          $to, $old = $moved[$i]
          if ([IO.File]::Exists($to)) { [IO.File]::Delete($to) }
          if ($old) { [IO.File]::Move($old, $to) }
        }
        throw "couldn't put masir into ${dir}: $cause"
      }
      foreach ($pair in $moved) {
        if ($pair[1]) { Remove-Item -LiteralPath $pair[1] -Force -ErrorAction SilentlyContinue }
      }
      if ($keepGeo) { Write-Host "Kept the geo data in ${dir}: it isn't what masir installed." -ForegroundColor DarkGray }

      $added = $false
      if (-not (@(Get-PathDirs ([Environment]::GetEnvironmentVariable('Path', 'Machine'))) -contains $dir)) {
        try {
          $added = Add-UserPath $dir
        } catch {
          Write-Host "warning: couldn't add $dir to your PATH, so add it yourself: $($_.Exception.GetBaseException().Message)" -ForegroundColor Yellow
        }
      }
      # This window too, for the script run at a prompt.
      if (-not (@(Get-PathDirs $env:Path) -contains $dir)) { $env:Path = "$env:Path".TrimEnd(';') + ";$dir" }

      $verb = 'installed'
      if ($replaced) { $verb = 'updated' }
      Write-Host "masir v$number was ${verb}: $exe" -ForegroundColor Green
      if ($added) {
        Write-Host "Added $dir to your PATH. If a terminal can't find masir, open a new one, or run:"
        Write-Host "  `$env:Path += ';$dir'"
      }
      $first = Find-Masir
      if ($first -and $first -ne $exe) {
        Write-Host "warning: another masir comes first on your PATH: $first" -ForegroundColor Yellow
      }
      # The service runs a copy of its own, which this didn't touch.
      $service = $null
      try { $service = Get-Service -Name masir -ErrorAction SilentlyContinue } catch {}
      if ($service -and -not $requested) {
        Write-Host "The background service has its own copy: ``masir update`` brings it up to date." -ForegroundColor DarkGray
      }

      Write-Host ""
      Write-Host "Next:"
      Write-Host ""
      Write-Host "  masir sub add <url>   add your subscription"
      Write-Host "  masir connect         turn masir on"
      Write-Host "  masir --help          everything else"
    } finally {
      foreach ($folder in $tmp, $stage) {
        if ($folder) { Remove-Item -LiteralPath $folder -Recurse -Force -ErrorAction SilentlyContinue }
      }
    }
  } catch {
    $reason = $_.Exception.Message
    if ($FromFile) {
      Write-Host "error: $reason" -ForegroundColor Red
      exit 1
    }
    throw "masir install failed: $reason"
  }
} -Version $Version -FromFile ([bool]$PSCommandPath)
