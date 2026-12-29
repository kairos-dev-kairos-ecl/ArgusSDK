#Requires -Version 7
# Builds the Windows x86_64 MSI. Used by both CI and the release workflow so the
# installer that is tested is built the same way as the one that ships.
param(
    [Parameter(Mandatory)] [string] $Version,  # numeric x.y.z
    [Parameter(Mandatory)] [string] $Exe,      # path to argus-agent.exe (x86_64)
    [Parameter(Mandatory)] [string] $OutFile,
    [string] $StageDir = "build",
    [switch] $StageOnly
)
$ErrorActionPreference = "Stop"
$root = Resolve-Path "$PSScriptRoot/../.."

New-Item -ItemType Directory -Force $StageDir | Out-Null
Copy-Item $Exe "$StageDir/argus-agent.exe" -Force

# A service has no console, so enable file logging. The path MUST be
# single-quoted: in a double-quoted YAML string "\l" is an invalid escape, which
# makes the whole config unparseable and stops the service from starting.
$pattern = '(?m)^\s*#\s*file:\s*"/var/log/argus-agent/agent\.log"'
$config = Get-Content "$root/config/agent.default.yaml" -Raw
if ($config -notmatch $pattern) { throw "logging.file placeholder not found in agent.default.yaml" }
$config -replace $pattern, "  file: 'C:\ProgramData\argus-agent\logs\agent.log'" |
    Set-Content "$StageDir/agent.yaml" -NoNewline

(Get-Content "$PSScriptRoot/argus-agent.wxs" -Raw) -replace '__VERSION__', $Version |
    Set-Content "$StageDir/argus-agent.wxs" -NoNewline

if ($StageOnly) { return }

wix build "$StageDir/argus-agent.wxs" -arch x64 -b $StageDir -o $OutFile
if ($LASTEXITCODE -ne 0) { throw "wix build failed with exit code $LASTEXITCODE" }
