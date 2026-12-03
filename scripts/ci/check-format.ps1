$ErrorActionPreference = 'Stop'
$files = @(git ls-files -- '*.go')
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
foreach ($file in $files) {
    $unformatted = gofmt -l $file
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    if ($unformatted) {
        Write-Error "Unformatted Go file: $unformatted"
    }
}
