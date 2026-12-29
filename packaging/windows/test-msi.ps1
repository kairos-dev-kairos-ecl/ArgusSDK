#Requires -Version 7
# Installs the MSI, checks the service stays up and healthy, then uninstalls it.
# Needs an elevated shell. Intended for disposable CI machines.
param([Parameter(Mandatory)] [string] $Msi)
$ErrorActionPreference = "Stop"
$Msi = (Resolve-Path $Msi).Path
$log = Join-Path ([IO.Path]::GetTempPath()) "argus-msi.log"

function Invoke-Msi([string] $Mode) {
    $p = Start-Process msiexec -ArgumentList $Mode, "`"$Msi`"", "/qn", "/norestart", "/l*v", "`"$log`"" -PassThru
    if (-not $p.WaitForExit(300000)) { $p.Kill(); throw "msiexec $Mode timed out" }
    if ($p.ExitCode -ne 0) { throw "msiexec $Mode failed with exit code $($p.ExitCode)" }
}

try {
    Invoke-Msi "/i"
    Start-Sleep -Seconds 10 # catch a service that starts and then exits
    $state = (Get-Service argus-agent).Status
    if ($state -ne "Running") { throw "service is $state, expected Running" }
    $health = Invoke-WebRequest "http://127.0.0.1:9090/healthz" -TimeoutSec 10
    if ($health.StatusCode -ne 200) { throw "/healthz returned $($health.StatusCode)" }
    if (-not (Test-Path "C:\ProgramData\argus-agent\logs\agent.log")) { throw "agent.log was not created" }
    # The default output is unreachable, so an event must land in the disk buffer.
    $span = '{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"chat","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"chat"}}]}]}]}]}'
    Invoke-WebRequest "http://127.0.0.1:4318/v1/traces" -Method Post -ContentType "application/json" -Body $span -TimeoutSec 10 | Out-Null
    $deadline = (Get-Date).AddSeconds(45)
    while (-not (Get-ChildItem "C:\ProgramData\argus-agent\buffer\wal-*.seg" -ErrorAction Ignore | Where-Object Length -gt 0)) {
        if ((Get-Date) -gt $deadline) { throw "event was not buffered to disk" }
        Start-Sleep -Seconds 1
    }
    Invoke-Msi "/x"
    if (Get-Service argus-agent -ErrorAction Ignore) { throw "service still present after uninstall" }
    Write-Output "MSI install, service health and uninstall OK"
} catch {
    if (Test-Path $log) { Get-Content $log -Tail 80 }
    Get-WinEvent -FilterHashtable @{ LogName = "Application"; ProviderName = "argus-agent" } -MaxEvents 5 -ErrorAction Ignore | Format-List TimeCreated, Message
    throw
}
