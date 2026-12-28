# Run by go.yml on a throwaway Windows machine, as an administrator: installs the service beside a pretend Python app,
# then checks that it plays, comes back after a crash, drops a version that doesn't hold up, and can be taken off.
$ErrorActionPreference = "Stop"
$root = "$env:ProgramData\XI Lighting"
$exe = "$PWD\xi-lighting.exe"

function State { try { Invoke-RestMethod http://127.0.0.1:8786/state -TimeoutSec 3 } catch { $null } }
function Until($what, [scriptblock]$ok, $seconds = 40) {
  $end = (Get-Date).AddSeconds($seconds)
  while ((Get-Date) -lt $end) { if (& $ok) { Write-Host "ok: $what"; return }; Start-Sleep -Milliseconds 500 }
  Get-Content "$root\lighting.log" -ErrorAction SilentlyContinue | Write-Host
  throw "never: $what"
}
function Player { Get-CimInstance Win32_Process -Filter "Name='xi-lighting.exe'" | Where-Object { $_.CommandLine -match ' run ' } }

$old = "$env:RUNNER_TEMP\old app"
New-Item -ItemType Directory "$old\media" -Force | Out-Null
'{"config_version":2,"fps":30,"zones":[{"id":"a","name":"Array","ip":"127.0.0.1","subnet":3,"rows":12,"cols":35,"layout":"L","row_per_universe":true,"enabled":true}]}' | Set-Content "$old\xi_config.json"
"x" | Set-Content "$old\media\note.txt"

& $exe install -old $old
if ($LASTEXITCODE) { throw "install failed" }
Until "it plays with the old settings" { $s = State; $s -and $s.fps -ge 28 -and $s.fps -le 32 -and $s.boxes[0].ip -eq "127.0.0.1" }
if (-not (Test-Path "$root\media\note.txt")) { throw "the media wasn't copied" }
$service = Get-CimInstance Win32_Service -Filter "Name='XILighting'"
if ($service.StartMode -ne "Auto" -or $service.StartName -notmatch "LocalService") { throw "service: $($service.StartMode) $($service.StartName)" }
Until "the settings are saved by the service" { (Get-Content "$root\xi_config.json" -Raw) -match '"master_level"' -or (Restart-Service XILighting) }

$first = (Player).ProcessId
Stop-Process -Id $first -Force
Until "it starts again after a crash" { $p = Player; $p -and $p.ProcessId -ne $first -and (State) }

$keeper = Get-CimInstance Win32_Process -Filter "Name='xi-lighting.exe'" | Where-Object { $_.CommandLine -match ' service ' }
Stop-Process -Id $keeper.ProcessId -Force
Until "Windows starts the service again" { $k = Get-CimInstance Win32_Process -Filter "Name='xi-lighting.exe'" | Where-Object { $_.CommandLine -match ' service ' }; $k -and $k.ProcessId -ne $keeper.ProcessId -and (State) } 60
if (@(Player).Count -ne 1) { throw "$(@(Player).Count) programs are playing" }

Stop-Service XILighting
if (Player) { throw "it still plays after the service stopped" }
New-Item -ItemType Directory "$root\versions\bad" -Force | Out-Null
Copy-Item "$env:SystemRoot\System32\where.exe" "$root\versions\bad\xi-lighting.exe"
'{"current":"bad","previous":"","trial":true,"failures":0,"bad":[]}' | Set-Content "$root\versions.json"
Start-Service XILighting
Until "a bad version is dropped" { $s = State; $s -and $s.version -eq "1111111" -and $s.update -match "didn't hold up" }

# the old app has the lights while it's open
Copy-Item "$env:SystemRoot\System32\ping.exe" "$old\XI Pattern Master.exe"
$app = Start-Process "$old\XI Pattern Master.exe" -ArgumentList "-n 60 127.0.0.1" -PassThru
Until "it waits while the old app is open" { $s = State; $s -and $s.problem -match "old Pattern Master" }
Stop-Process -Id $app.Id -Force
Until "and goes on after" { $s = State; $s -and -not $s.problem }

if (@(Get-NetFirewallRule -DisplayName "XI Lighting").Count -ne 2) { throw "firewall rules" }
& $exe install -old $old  # again, over a running one
if ($LASTEXITCODE) { throw "the second install failed" }
Until "a second install works" { State }
& $exe uninstall
if ($LASTEXITCODE) { throw "uninstall failed" }
Until "it's gone" { -not (Get-Service XILighting -ErrorAction SilentlyContinue) -and -not (Player) }
Get-Content "$root\lighting.log"

# The half a person runs, twice: with the old app set to start with the PC, and with only its window open
$person = "$PWD\person.exe"
$run = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
if (-not (Test-Path $run)) { New-Item $run -Force | Out-Null }
foreach ($start in $true, $false) {
  Remove-Item $root -Recurse -Force
  $app = Start-Process "$old\XI Pattern Master.exe" -ArgumentList "-n 90 127.0.0.1" -PassThru
  if ($start) { Set-ItemProperty $run "XI Pattern Master" "`"$old\XI Pattern Master.exe`" --minimized" }
  $env:XI_AS_PERSON = "1"
  & $person
  $code = $LASTEXITCODE
  Remove-Item Env:XI_AS_PERSON
  if ($code) { throw "the person's half failed (at startup: $start)" }
  Until "a person can install it (old app at startup: $start)" { $s = State; $s -and -not $s.problem -and $s.boxes[0].ip -eq "127.0.0.1" }
  if (-not $app.HasExited) { throw "the old app is still open" }
  if (Get-ItemProperty $run "XI Pattern Master" -ErrorAction SilentlyContinue) { throw "the old app still starts with the PC" }
  if (-not (Test-Path "$root\media\note.txt")) { throw "the media wasn't copied" }
  if (-not (Test-Path "$old\xi_config.json")) { throw "the old settings are gone" }
  & $exe uninstall
  Until "and take it off again" { -not (Get-Service XILighting -ErrorAction SilentlyContinue) -and -not (Player) }
}
# an open old app without settings: nothing may change
Move-Item "$old\xi_config.json" "$old\kept.json"
$app = Start-Process "$old\XI Pattern Master.exe" -ArgumentList "-n 60 127.0.0.1" -PassThru
$env:XI_AS_PERSON = "1"
& $person
if (-not $LASTEXITCODE -or $app.HasExited) { throw "it went on without the old settings" }
Remove-Item Env:XI_AS_PERSON
if (Get-Service XILighting -ErrorAction SilentlyContinue) { throw "it was installed without the old settings" }
Stop-Process -Id $app.Id -Force
exit 0
