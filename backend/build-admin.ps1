param(
    [string] $OutputPath = '',
    [switch] $UseExistingAssets
)

$ErrorActionPreference = 'Stop'
$frontendPath = Join-Path (Split-Path -Parent $PSScriptRoot) 'frontend'
$frontendDist = Join-Path $frontendPath 'dist'
$assetPath = Join-Path $PSScriptRoot 'internal/adminweb/dist'
$env:GOTOOLCHAIN = 'local'

if (-not $UseExistingAssets) {
    Push-Location -LiteralPath $frontendPath
    try {
        pnpm run build
        if ($LASTEXITCODE -ne 0) {
            throw 'Management frontend build failed.'
        }
    } finally {
        Pop-Location
    }
}

if (-not (Test-Path -LiteralPath (Join-Path $frontendDist 'index.html') -PathType Leaf)) {
    throw 'The management frontend build is missing dist/index.html.'
}
if ($OutputPath -eq '') {
    $binaryName = if ($IsWindows) { 'relay-leaf.exe' } else { 'relay-leaf' }
    $OutputPath = Join-Path $PSScriptRoot $binaryName
}
$OutputPath = [IO.Path]::GetFullPath($OutputPath, (Get-Location).ProviderPath)

if (Test-Path -LiteralPath $assetPath) {
    $expected = [IO.Path]::GetFullPath($assetPath)
    $actual = (Resolve-Path -LiteralPath $assetPath).ProviderPath
    $item = Get-Item -LiteralPath $actual -Force
    if ($actual -ne $expected -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw 'The management embed directory is outside its expected location.'
    }
    Remove-Item -LiteralPath $actual -Recurse -Force
}
New-Item -ItemType Directory -Path $assetPath | Out-Null
try {
    Get-ChildItem -LiteralPath $frontendDist | ForEach-Object {
        Copy-Item -LiteralPath $_.FullName -Destination $assetPath -Recurse
    }
    Push-Location -LiteralPath $PSScriptRoot
    try {
        go build -tags adminweb -o $OutputPath ./cmd/relay-leaf
        if ($LASTEXITCODE -ne 0) {
            throw 'relay-leaf build failed.'
        }
    } finally {
        Pop-Location
    }
} finally {
    $actual = (Resolve-Path -LiteralPath $assetPath).ProviderPath
    if ($actual -eq [IO.Path]::GetFullPath($assetPath)) {
        Remove-Item -LiteralPath $actual -Recurse -Force
    }
}
