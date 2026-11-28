# Manage an isolated MongoDB replica set for Fleet integration tests.
[CmdletBinding()]
param(
    [ValidateSet('up','test','down','status','run')]
    [string]$Action = 'run',
    [ValidateRange(1024,65535)][int]$Port = 27018,
    [string]$Image = 'mongo@sha256:6657bf2413fefc5be649390318f5b4cd7328e982722f8ce2ac6dfa6f0a42cb03'
)
$ErrorActionPreference = 'Stop'
$Name = 'fleet-mongo-test'
$OwnerLabel = 'ar-imms.fleet.integration=true'
$Uri = "mongodb://127.0.0.1:$Port/?replicaSet=rs0&directConnection=true"
$Root = Split-Path -Parent $PSScriptRoot

function Invoke-DockerChecked {
    & docker @args
    if ($LASTEXITCODE -ne 0) { throw "Docker failed (exit $LASTEXITCODE)." }
}

function Get-TestContainer {
    $ids = @(Invoke-DockerChecked ps -a --filter "name=^/$Name$" --format '{{.ID}}')
    if ($ids.Count -eq 0) { return $null }
    $info = (Invoke-DockerChecked inspect $ids[0] | ConvertFrom-Json)[0]
    if ($info.Config.Labels.'ar-imms.fleet.integration' -ne 'true') {
        throw "Container $Name is not owned by this script; refusing to modify it."
    }
    return $info
}

function Assert-Port($Container) {
    $bindings = @($Container.HostConfig.PortBindings.'27017/tcp')
    if ($bindings.Count -ne 1 -or $bindings[0].HostIp -ne '127.0.0.1' -or $bindings[0].HostPort -ne "$Port") {
        throw "Existing test container has a different port mapping. Use down first."
    }
}

function Wait-Primary {
    $deadline = [DateTime]::UtcNow.AddSeconds(90)
    $js = "try { rs.status(); } catch (e) { if (e.code === 94) { rs.initiate({_id:'rs0',members:[{_id:0,host:'localhost:27017'}]}); } } quit(db.hello().isWritablePrimary ? 0 : 1);"
    while ([DateTime]::UtcNow -lt $deadline) {
        & docker exec $Name mongosh --quiet --eval $js *> $null
        if ($LASTEXITCODE -eq 0) { return }
        Start-Sleep -Seconds 2
    }
    throw 'MongoDB did not become writable primary within 90 seconds.'
}

function Start-TestEnvironment {
    $container = Get-TestContainer
    if ($null -eq $container) {
        Invoke-DockerChecked run -d --name $Name --label $OwnerLabel -p "127.0.0.1:${Port}:27017" $Image --replSet rs0 --bind_ip_all | Out-Host
    } else {
        Assert-Port $container
        if (-not $container.State.Running) { Invoke-DockerChecked start $Name | Out-Host }
    }
    Wait-Primary
    Write-Host "MongoDB integration environment ready on port $Port."
}

function Stop-TestEnvironment {
    if ($null -ne (Get-TestContainer)) {
        Invoke-DockerChecked rm -f -v $Name | Out-Host
    }
}

function Invoke-IntegrationTests {
    $container = Get-TestContainer
    if ($null -eq $container -or -not $container.State.Running) { throw 'Run up first.' }
    Assert-Port $container
    Wait-Primary
    if (-not (Test-Path (Join-Path $Root 'go.mod'))) { throw 'Place this script in the repository scripts directory.' }
    $oldUri = $env:FLEET_MONGODB_URI
    $oldRequired = $env:FLEET_REQUIRE_INTEGRATION
    Push-Location $Root
    try {
        $env:FLEET_MONGODB_URI = $Uri
        $env:FLEET_REQUIRE_INTEGRATION = 'true'
        & go test -tags integration -count=1 -v ./internal/contexts/identity/infrastructure/mongodb/... ./internal/platform/mongodb/...
        if ($LASTEXITCODE -ne 0) { throw "Integration tests failed (exit $LASTEXITCODE)." }
    } finally {
        $env:FLEET_MONGODB_URI = $oldUri
        $env:FLEET_REQUIRE_INTEGRATION = $oldRequired
        Pop-Location
    }
}

try {
    switch ($Action) {
        'up' { Start-TestEnvironment }
        'test' { Invoke-IntegrationTests }
        'down' { Stop-TestEnvironment }
        'status' {
            $container = Get-TestContainer
            if ($null -eq $container) { Write-Host 'Test container absent.' }
            else { Invoke-DockerChecked ps -a --filter "name=^/$Name$" }
        }
        'run' {
            if ($null -ne (Get-TestContainer)) { throw 'Test container already exists. Use test or down before run.' }
            try { Start-TestEnvironment; Invoke-IntegrationTests }
            finally { Stop-TestEnvironment }
        }
    }
} catch {
    Write-Error -ErrorAction Continue $_
    exit 1
}
