param([Parameter(Mandatory)][string]$Image)
$ErrorActionPreference = 'Stop'
$archive = Join-Path ([System.IO.Path]::GetTempPath()) "fleet-image-$([guid]::NewGuid()).tar"
try {
    docker save $Image -o $archive
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    docker run --rm -v "${archive}:/image.tar:ro" `
        ghcr.io/aquasecurity/trivy:0.69.3@sha256:bcc376de8d77cfe086a917230e818dc9f8528e3c852f7b1aff648949b6258d1c `
        image --input /image.tar --scanners vuln --severity HIGH,CRITICAL --exit-code 1
    exit $LASTEXITCODE
} finally {
    Remove-Item -LiteralPath $archive -Force -ErrorAction SilentlyContinue
}
