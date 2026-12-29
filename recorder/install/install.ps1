param(
  [switch] $NonInteractive,
  [switch] $Update,
  [string] $Controller,
  [string] $Id = 'local',
  [string] $SecretEnv,
  [switch] $Connections,
  [string] $SHA256
)
$ErrorActionPreference = 'Stop'
$binary = Join-Path $env:LOCALAPPDATA 'zashboard-recorder\zashboard-recorder.exe'
$config = Join-Path $env:APPDATA 'zashboard-recorder\config.json'
$taskName = 'Zashboard Runtime Recorder'
$candidate = Join-Path $PSScriptRoot 'zashboard-recorder.exe'
function Run-Recorder([string[]] $ArgumentList) {
  & $candidate @ArgumentList
  if ($LASTEXITCODE -ne 0) { throw "Recorder command failed ($LASTEXITCODE)." }
}
if ($Update) { $NonInteractive = $true }
if ($NonInteractive -and !$SHA256) { throw 'Supply the exact released raw binary SHA256.' }
if ($SHA256 -and (Get-FileHash -Algorithm SHA256 -LiteralPath $candidate).Hash -ne $SHA256) { throw 'Binary SHA256 mismatch.' }
if ($Update -and (!(Test-Path -LiteralPath $binary) -or !(Test-Path -LiteralPath $config) -or $Controller -or $SecretEnv -or $Connections)) {
  throw 'Update requires an existing installation with no new binding options.'
}
$oldTask = Get-ScheduledTask -TaskName $taskName -TaskPath '\' -ErrorAction SilentlyContinue
if ($Update -and !$oldTask) { throw 'Existing per-user Recorder task not found.' }
if ($oldTask -and $oldTask.State -eq 'Disabled') { throw 'Existing Recorder task is disabled. Enable it explicitly before installing an active service.' }
if ($oldTask -and ($oldTask.Actions.Count -ne 1 -or $oldTask.Actions[0].Execute -ne $binary -or $oldTask.Actions[0].Arguments -ne ('serve --config "' + $config + '"'))) {
  throw 'Existing task does not belong to this installer.'
}
if (!$NonInteractive) {
  $Controller = Read-Host 'Controller base URL (empty = keep current bindings)'
  if ($Controller) {
    $Id = Read-Host 'Stable backend ID [local]'; if (!$Id) { $Id = 'local' }
    $secret = Read-Host 'Controller secret (empty if none)' -AsSecureString
    if ($secret.Length) {
      $env:ZASHBOARD_SETUP_SECRET = [System.Net.NetworkCredential]::new('', $secret).Password
      $SecretEnv = 'ZASHBOARD_SETUP_SECRET'
    }
    $secret.Dispose()
    $Connections = (Read-Host 'Record sampled connection destinations and processes for this device? [y/N]') -eq 'y'
  }
}
if (!(Test-Path -LiteralPath $config) -and !$Controller) { throw 'A new installation requires an authorized Controller binding.' }
try {
  if (!(Test-Path -LiteralPath $config)) { Run-Recorder @('init','--config',$config) }
  if ($Controller) {
    $options = @('add','--config',$config,'--id',$Id,'--url',$Controller)
    if ($Connections) { $options += '--connections' }
    if ($SecretEnv) { $options += '--secret-env',$SecretEnv }
    Run-Recorder $options
  }
} finally {
  Remove-Item Env:ZASHBOARD_SETUP_SECRET -ErrorAction SilentlyContinue
}
New-Item -ItemType Directory -Force -Path (Split-Path $binary) | Out-Null
# Stage before stopping only this process. An existing task is never
# re-registered: preserve its repetition/restart guard and owner settings.
$staged = "$binary.new"
Copy-Item -LiteralPath $candidate -Destination $staged -Force
$restoreTask = $false
try {
  if ($oldTask) {
    Disable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
    $restoreTask = $true
    Stop-ScheduledTask -TaskName $taskName -TaskPath '\'
  }
  if (Test-Path -LiteralPath $binary) { [System.IO.File]::Replace($staged, $binary, [NullString]::Value) }
  else { Move-Item -LiteralPath $staged -Destination $binary }
} finally {
  Remove-Item -LiteralPath $staged -ErrorAction SilentlyContinue
  if ($restoreTask) { Enable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null }
}
if (!$oldTask) {
  $account = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
  $action = New-ScheduledTaskAction -Execute $binary -Argument ('serve --config "' + $config + '"')
  $logon = New-ScheduledTaskTrigger -AtLogOn -User $account
  $repeat = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(5) -RepetitionInterval (New-TimeSpan -Minutes 5)
  $principal = New-ScheduledTaskPrincipal -UserId $account -LogonType Interactive -RunLevel Limited
  $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -StartWhenAvailable
  Register-ScheduledTask -TaskName $taskName -TaskPath '\' -Action $action -Trigger @($logon,$repeat) -Principal $principal -Settings $settings | Out-Null
}
Start-ScheduledTask -TaskName $taskName -TaskPath '\'
for ($i = 0; $i -lt 15; $i++) {
  $result = & $binary status --config $config 2>$null
  if ($LASTEXITCODE -eq 0) { $result; exit 0 }
  Start-Sleep -Seconds 4
}
& $binary status --config $config
exit $LASTEXITCODE
