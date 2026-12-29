$ErrorActionPreference = 'Stop'
$binary = Join-Path $env:LOCALAPPDATA 'zashboard-recorder\zashboard-recorder.exe'
$config = Join-Path $env:APPDATA 'zashboard-recorder\config.json'
$taskName = 'Zashboard Runtime Recorder'
function Run-Recorder([string[]] $ArgumentList) {
  & $binary @ArgumentList
  if ($LASTEXITCODE -ne 0) { throw "Recorder command failed ($LASTEXITCODE)." }
}
$oldTask = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
if ($oldTask -and $oldTask.Actions[0].Execute -ne $binary) { throw 'Existing task does not belong to this installer.' }
if ($oldTask) { Stop-ScheduledTask -TaskName $taskName }
New-Item -ItemType Directory -Force -Path (Split-Path $binary) | Out-Null
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'zashboard-recorder.exe') -Destination $binary -Force
if (!(Test-Path -LiteralPath $config)) { Run-Recorder @('init','--config',$config) }
$url = Read-Host 'Controller base URL (empty = keep current bindings)'
if ($url) {
  $id = Read-Host 'Stable backend ID [local]'; if (!$id) { $id = 'local' }
  $secret = Read-Host 'Controller secret (empty if none)' -AsSecureString
  $options = @('add','--config',$config,'--id',$id,'--url',$url)
  if ((Read-Host 'Record sampled connection destinations and processes for this device? [y/N]') -eq 'y') { $options += '--connections' }
  try {
    if ($secret.Length) {
      $env:ZASHBOARD_SETUP_SECRET = [System.Net.NetworkCredential]::new('', $secret).Password
      $options += '--secret-env','ZASHBOARD_SETUP_SECRET'
    }
    Run-Recorder $options
  } finally { Remove-Item Env:ZASHBOARD_SETUP_SECRET -ErrorAction SilentlyContinue; $secret.Dispose() }
}
$account = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$action = New-ScheduledTaskAction -Execute $binary -Argument ('serve --config "' + $config + '"')
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $account
$principal = New-ScheduledTaskPrincipal -UserId $account -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $taskName
Write-Host "Started $taskName. Authorized local deployment: verify service, then issue/open privately: zashboard-recorder pair --id <backend> --origin <loopback-origin> --dashboard <dashboard-url> --managed-link"
