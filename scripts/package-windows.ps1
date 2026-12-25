# Build on Windows x64 with Go, WiX 5 and WixToolset.UI.wixext.
param([string]$UIExtension = 'WixToolset.UI.wixext')
$ErrorActionPreference = 'Stop'
Push-Location -LiteralPath (Join-Path $PSScriptRoot '..')
$stage = $null
$oldOS, $oldArch, $oldCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
try {
    if ($env:OS -ne 'Windows_NT') { throw 'Run this script on Windows x64.' }
    Get-Command go.exe, wix.exe -CommandType Application | Out-Null
    $dist = (New-Item -ItemType Directory -Force -Path dist).FullName
    $stage = (New-Item -ItemType Directory -Path $dist -Name ('.codex-go-package.' + [guid]::NewGuid().ToString('N'))).FullName
    $exe = Join-Path $stage 'codex-go.exe'
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = 'windows', 'amd64', '0'
    go.exe build -trimpath -ldflags="-s -w" -o $exe ./cmd/codex-go
    if ($LASTEXITCODE -ne 0) { throw 'Go build failed.' }
    $output = & $exe version
    if ($LASTEXITCODE -ne 0 -or $output -notmatch '^codex-go (\d+\.\d+\.\d+)$') {
        throw 'Cannot determine codex-go version.'
    }
    $version = $Matches[1]
    $name = "codex-go-$version-windows-amd64.msi"
    $msi = Join-Path $stage $name
    $licenses = (Get-ChildItem -Path 'third_party\*-LICENSE.txt' -File).Name -join ';'
    if (!$licenses) { throw 'Missing third-party licenses.' }
    wix.exe build packaging/windows/codex-go.wxs -arch x64 -culture zh-CN -ext $UIExtension `
        -d "Version=$version" -d "Licenses=$licenses" -d "GatewayExe=$exe" -pdbtype none -out $msi
    if ($LASTEXITCODE -ne 0) { throw 'MSI build failed. Check WiX and its matching UI extension.' }
    # ICE91 only concerns per-machine installs. This package is per-user.
    wix.exe msi validate -sice ICE91 $msi
    if ($LASTEXITCODE -ne 0) { throw 'MSI validation failed.' }
    $hash = (Get-FileHash -LiteralPath $msi -Algorithm SHA256).Hash.ToLowerInvariant()
    [IO.File]::WriteAllText("$msi.sha256", "$hash  $name`n", [Text.Encoding]::ASCII)
    Move-Item -LiteralPath $msi, "$msi.sha256" -Destination $dist -Force
    Write-Output "Created dist/$name and dist/$name.sha256"
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $oldOS, $oldArch, $oldCGO
    if ($stage -and (Test-Path -LiteralPath $stage)) {
        Remove-Item -LiteralPath $stage -Recurse -Force
    }
    Pop-Location
}
