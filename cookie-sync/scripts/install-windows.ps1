# Register cookie-sync-host as a Native Messaging host for one browser.
# Usage:
#   .\install-windows.ps1 -Browser chrome [-Binary C:\path\to\cookie-sync-host.exe]
param(
  [ValidateSet("chrome", "chromium", "edge", "brave", "firefox")]
  [string]$Browser = "chrome",
  [string]$Binary = ""
)

$ErrorActionPreference = "Stop"

$HostName = "com.cookiesync.host"
# Derived from extension/manifest.chromium.json "key".
$ExtensionId = "lakdnbdgmfmifeaeppclpjioocmocila"
$FirefoxExtensionId = "cookiesync@ytvault.local"

if (-not $Binary) {
  $Binary = Join-Path (Split-Path -Parent $PSScriptRoot) "bin\cookie-sync-host.exe"
}
if (-not (Test-Path -LiteralPath $Binary -PathType Leaf)) {
  throw "Host binary not found: $Binary"
}
$Binary = (Resolve-Path -LiteralPath $Binary).Path
if ($Binary -match "[\x00-\x1f]") {
  throw "Host binary path contains control characters"
}

$manifestDir = Join-Path $env:APPDATA "cookie-sync"
New-Item -ItemType Directory -Force -Path $manifestDir | Out-Null
$manifestPath = Join-Path $manifestDir "$HostName.json"

if ($Browser -eq "firefox") {
  $manifest = [ordered]@{
    name               = $HostName
    description        = "YtVault cookie-sync native host"
    path               = $Binary
    type               = "stdio"
    allowed_extensions = @($FirefoxExtensionId)
  }
  $registryBase = "Software\Mozilla\NativeMessagingHosts\$HostName"
} else {
  $manifest = [ordered]@{
    name            = $HostName
    description     = "YtVault cookie-sync native host"
    path            = $Binary
    type            = "stdio"
    allowed_origins = @("chrome-extension://$ExtensionId/")
  }
  switch ($Browser) {
    "chrome"   { $registryBase = "Software\Google\Chrome\NativeMessagingHosts\$HostName" }
    "chromium" { $registryBase = "Software\Chromium\NativeMessagingHosts\$HostName" }
    "edge"     { $registryBase = "Software\Microsoft\Edge\NativeMessagingHosts\$HostName" }
    "brave"    { $registryBase = "Software\BraveSoftware\Brave-Browser\NativeMessagingHosts\$HostName" }
  }
}

$json = $manifest | ConvertTo-Json -Depth 4
$tmpManifest = Join-Path $manifestDir "$HostName.json.tmp"
[System.IO.File]::WriteAllText($tmpManifest, $json, (New-Object System.Text.UTF8Encoding($false)))
Move-Item -LiteralPath $tmpManifest -Destination $manifestPath -Force

$key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey($registryBase)
try {
  $key.SetValue("", $manifestPath)
} finally {
  $key.Close()
}

Write-Host "Installed $HostName for $Browser"
Write-Host "Manifest: $manifestPath"
Write-Host "Registry: HKCU\$registryBase"
Write-Host "Reminder: place config.json next to the binary (or set COOKIE_SYNC_CONFIG)."
