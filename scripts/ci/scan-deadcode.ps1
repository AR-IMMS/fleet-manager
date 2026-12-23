param(
  [string]$ReportPath = "deadcode-report.txt",
  [switch]$WriteReport
)

$ErrorActionPreference = "Continue"

function Resolve-Tool {
  param(
    [string]$Name,
    [string]$FallbackPath
  )
  $cmd = Get-Command $Name -ErrorAction SilentlyContinue
  if ($cmd) {
    return $cmd.Source
  }
  if ($FallbackPath -and (Test-Path $FallbackPath)) {
    return $FallbackPath
  }
  return $null
}

$goPath = (& go env GOPATH 2>$null).Trim()
$goBin = if ($goPath) { Join-Path $goPath "bin" } else { $null }
$deadcodeExe = Resolve-Tool -Name "deadcode" -FallbackPath $(if ($goBin) { Join-Path $goBin "deadcode.exe" } else { $null })
$golangciExe = Resolve-Tool -Name "golangci-lint" -FallbackPath $(if ($goBin) { Join-Path $goBin "golangci-lint.exe" } else { $null })

if (-not $deadcodeExe) {
  Write-Error "deadcode is not installed. Run: go install golang.org/x/tools/cmd/deadcode@latest"
  exit 1
}
if (-not $golangciExe) {
  Write-Error "golangci-lint is not installed. Install golangci-lint v2 and ensure it is on PATH or in GOPATH/bin."
  exit 1
}

$sections = New-Object System.Collections.Generic.List[string]

$sections.Add("=== deadcode -test=false ./... ===")
$deadcodeOut = & $deadcodeExe -test=false ./... 2>&1 | Out-String
if ($deadcodeOut.Trim()) {
  $sections.Add($deadcodeOut.TrimEnd())
} else {
  $sections.Add("(no unreachable production functions found)")
}

$sections.Add("")
$sections.Add("=== golangci-lint (unused,unparam,ineffassign) ===")
$lintOut = & $golangciExe run --no-config --default=none -E unused,unparam,ineffassign --max-issues-per-linter=0 --max-same-issues=0 ./... 2>&1 | Out-String
if ($lintOut.Trim()) {
  $sections.Add($lintOut.TrimEnd())
} else {
  $sections.Add("(no issues found)")
}

$sections.Add("")
$sections.Add("=== go mod tidy -diff ===")
$tidyOut = & go mod tidy -diff 2>&1 | Out-String
if ($tidyOut.Trim()) {
  $sections.Add($tidyOut.TrimEnd())
} else {
  $sections.Add("(go.mod and go.sum are tidy)")
}

$fullOutput = ($sections -join [Environment]::NewLine) + [Environment]::NewLine

if ($WriteReport) {
  [System.IO.File]::WriteAllText($ReportPath, $fullOutput, [System.Text.UTF8Encoding]::new($false))
  Write-Host "Wrote dead-code report to $ReportPath"
} else {
  Write-Output $fullOutput
}
