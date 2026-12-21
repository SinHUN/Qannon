param(
    [string]$Image = 'qannon:0.1.0',
    [switch]$Browser,
    [switch]$Lifecycle
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$project = 'qannon-smoke-' + [Guid]::NewGuid().ToString('N').Substring(0, 10)
$compose = @('compose', '--project-name', $project, '--file', (Join-Path $root 'compose.yaml'))
$previous = @{}
$override = Join-Path ([System.IO.Path]::GetTempPath()) ($project + '.yaml')

function Invoke-Docker {
    & docker @args
    if ($LASTEXITCODE -ne 0) { throw "Docker command failed with exit code $LASTEXITCODE." }
}

try {
    $settings = @{
        QANNON_IMAGE = $Image
        QANNON_BIND_IP = '127.0.0.1'
        QANNON_PORT = '0'
        QANNON_BASE_URL = $null
        QANNON_CONTROL_TOKEN = $null
        QANNON_TEST_CONTROL_TOKEN = $null
        QANNON_NETWORK_ENABLED = 'false'
    }
    if ($Lifecycle) {
        $bytes = New-Object byte[] 32
        $random = [Security.Cryptography.RandomNumberGenerator]::Create()
        try { $random.GetBytes($bytes) } finally { $random.Dispose() }
        $token = ([BitConverter]::ToString($bytes) -replace '-', '').ToLowerInvariant()
        $settings.QANNON_CONTROL_TOKEN = $token
        $settings.QANNON_TEST_CONTROL_TOKEN = $token
        # A dynamically published Docker port can change when the container restarts.
        $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
        try {
            $listener.Start()
            $settings.QANNON_PORT = [string]$listener.LocalEndpoint.Port
        } finally {
            $listener.Stop()
        }
        $compose += @('--file', (Join-Path $root 'compose.lifecycle.yaml'))
    }
    foreach ($name in $settings.Keys) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $settings[$name], 'Process')
    }

    @'
services:
  qannon:
    cpus: 0.5
    mem_limit: 96m
'@ | Set-Content -LiteralPath $override -Encoding ASCII
    $compose += @('--file', $override)

    Invoke-Docker @compose up --detach --wait --wait-timeout 60
    $address = (Invoke-Docker @compose port qannon 8080).Trim()
    if ($address -notmatch '^127\.0\.0\.1:[1-9][0-9]*$') { throw "Unexpected published address $address." }
    $base = "http://$address"
    $health = Invoke-RestMethod -Uri "$base/healthz" -TimeoutSec 5
    if ($health.status -ne 'ok') { throw 'Application health response is invalid.' }
    $network = Invoke-RestMethod -Uri "$base/api/v1/network" -TimeoutSec 5
    if ($network.enabled -ne $false -or $network.lastAttemptAt) {
        throw 'The offline smoke deployment must not query an external RPC.'
    }

    for ($attempt = 0; $attempt -lt 5; $attempt++) {
        $runtime = Invoke-RestMethod -Uri "$base/api/v1/runtime" -TimeoutSec 5
        if ($null -ne $runtime.process.cpuPercent) { break }
        Start-Sleep -Seconds 1
    }
    if ($runtime.os -ne 'linux' -or $runtime.architecture -ne 'amd64' -or !$runtime.version) {
        throw 'Expected a Linux amd64 Qannon runtime.'
    }
    if ($null -eq $runtime.process.cpuPercent -or $runtime.process.cpuSeconds -lt 0 -or $runtime.process.memoryBytes -le 0) {
        throw 'Qannon process metrics are missing or invalid.'
    }
    if ($runtime.cgroups.memory.limitBytes -ne 96MB -or $runtime.cgroups.memory.usageBytes -le 0 -or $runtime.cgroups.cpu.quotaCores -ne 0.5) {
        throw 'Reported cgroup readings do not match the test deployment.'
    }
    Write-Output ("Qannon process sample: {0:N1}% of one CPU, {1:N1} MiB RSS." -f
        $runtime.process.cpuPercent, ($runtime.process.memoryBytes / 1MB))

    $id = (Invoke-Docker @compose ps -q qannon).Trim()
    $container = (Invoke-Docker inspect $id | ConvertFrom-Json)[0]
    if ($container.State.Health.Status -ne 'healthy' -or $container.Config.User -ne '65532:65532' -or
        !$container.HostConfig.ReadonlyRootfs -or $container.HostConfig.Privileged -or
        $container.HostConfig.CapDrop -notcontains 'ALL' -or
        $container.HostConfig.SecurityOpt -notcontains 'no-new-privileges:true' -or $container.Mounts.Count -ne 1 -or
        $container.Mounts[0].Type -ne 'volume' -or $container.Mounts[0].Destination -ne '/var/lib/qannon' -or
        !$container.Mounts[0].RW) {
        throw 'The deployed container is unhealthy or has unexpected runtime permissions.'
    }

    foreach ($route in @('/', '/system', '/settings')) {
        $page = Invoke-WebRequest -UseBasicParsing -Uri "$base$route" -TimeoutSec 5
        $script = [regex]::Match($page.Content, 'src="(/assets/[^"]+\.js)"')
        if ($page.StatusCode -ne 200 -or !$script.Success -or !$page.Headers['Content-Security-Policy']) {
            throw "The UI failed its HTTP checks at $route."
        }
        $asset = Invoke-WebRequest -UseBasicParsing -Uri ($base + $script.Groups[1].Value) -TimeoutSec 5
        if ($asset.StatusCode -ne 200 -or !$asset.Content) { throw 'The frontend bundle failed to load.' }
    }

    if ($Browser -or $Lifecycle) {
        $env:QANNON_BASE_URL = $base
        Push-Location (Join-Path $root 'web')
        try {
            $npm = if ($env:OS -eq 'Windows_NT') { 'npm.cmd' } else { 'npm' }
            & $npm test -- --grep-invert '@container-lifecycle'
            if ($LASTEXITCODE -eq 0 -and $Lifecycle) {
                & $npm test -- --grep '@container-lifecycle'
            }
            if ($LASTEXITCODE -ne 0) {
                Invoke-Docker @compose ps --all
                Invoke-Docker @compose logs --tail 20
                throw 'Browser tests failed.'
            }
        } finally {
            Pop-Location
        }
    }
    if ($Lifecycle) {
        for ($attempt = 0; $attempt -lt 10; $attempt++) {
            $state = (Invoke-Docker inspect $id --format '{{.State.Status}} {{.State.ExitCode}} {{.RestartCount}}').Trim()
            if ($state -match '^exited 0 [1-9][0-9]*$') { break }
            Start-Sleep -Milliseconds 500
        }
        if ($state -notmatch '^exited 0 [1-9][0-9]*$') {
            throw "Docker did not record both a restart and a clean stop: $state."
        }
        Write-Output 'Docker recorded an automatic restart followed by a clean stop.'
    }
    Write-Output 'Qannon container smoke test passed.'
} finally {
    try {
        Invoke-Docker @compose down --volumes
    } finally {
        if (Test-Path -LiteralPath $override) { Remove-Item -LiteralPath $override -Force }
        foreach ($name in $previous.Keys) {
            [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process')
        }
    }
}
