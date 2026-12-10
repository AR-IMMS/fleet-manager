$ErrorActionPreference = 'Stop'

$repoRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$protoDir = Join-Path $repoRoot 'docs/shared/contracts/fleet-management/proto'
$committedDir = Join-Path $repoRoot 'internal/gen/fleet/v1'

if (-not (Test-Path (Join-Path $protoDir 'buf.yaml'))) {
    throw "Canonical proto directory not found: $protoDir"
}

$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("fleet-proto-check-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tempRoot | Out-Null
try {
    $workProto = Join-Path $tempRoot 'proto'
    Copy-Item -Recurse -Path $protoDir -Destination $workProto
    $template = @"
version: v2
plugins:
  - local: protoc-gen-go
    out: gen/go
    opt:
      - module=github.com/AR-IMMS/fleet-manager
  - local: protoc-gen-go-grpc
    out: gen/go
    opt:
      - module=github.com/AR-IMMS/fleet-manager
"@
    $templatePath = Join-Path $tempRoot 'buf.gen.go.yaml'
    [System.IO.File]::WriteAllText($templatePath, $template.Replace("`r`n", "`n"), [System.Text.UTF8Encoding]::new($false))

    Push-Location $workProto
    try {
        & buf lint
        if ($LASTEXITCODE -ne 0) { throw "buf lint failed (exit $LASTEXITCODE)" }
        & buf build
        if ($LASTEXITCODE -ne 0) { throw "buf build failed (exit $LASTEXITCODE)" }
        & buf generate --template $templatePath
        if ($LASTEXITCODE -ne 0) { throw "buf generate failed (exit $LASTEXITCODE)" }
    } finally {
        Pop-Location
    }

    $generatedDir = Join-Path $workProto 'gen/go/internal/gen/fleet/v1'
    $committedFiles = @(Get-ChildItem -File $committedDir | Sort-Object Name | ForEach-Object Name)
    $generatedFiles = @(Get-ChildItem -File $generatedDir | Sort-Object Name | ForEach-Object Name)
    if (($committedFiles -join ',') -ne ($generatedFiles -join ',')) {
        throw "Generated file set mismatch: committed=[$($committedFiles -join ',')] generated=[$($generatedFiles -join ',')]"
    }
    foreach ($name in $committedFiles) {
        $a = ([System.IO.File]::ReadAllText((Join-Path $committedDir $name))).Replace("`r`n", "`n")
        $b = ([System.IO.File]::ReadAllText((Join-Path $generatedDir $name))).Replace("`r`n", "`n")
        if ($a -ne $b) {
            throw "Generated Go binding drift detected in internal/gen/fleet/v1/$name"
        }
    }
    Write-Host "Proto lint, build, and Go binding drift check PASS ($($committedFiles -join ', '))."
} finally {
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $tempRoot
}
