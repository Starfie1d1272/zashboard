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
$owner = [System.Security.Principal.WindowsIdentity]::GetCurrent()
function Test-TaskOwner($task) {
  try {
    $taskOwner = if ($task.Principal.UserId -match '^S-1-') {
      [System.Security.Principal.SecurityIdentifier]::new($task.Principal.UserId)
    } else {
      [System.Security.Principal.NTAccount]::new($task.Principal.UserId).Translate([System.Security.Principal.SecurityIdentifier])
    }
    return ($taskOwner.Value -eq $owner.User.Value -and
      $task.Principal.LogonType -in @('Interactive','S4U') -and $task.Principal.RunLevel -eq 'Limited')
  } catch { return $false }
}
if ($oldTask -and !(Test-TaskOwner $oldTask)) {
  throw 'Existing task principal is not the expected per-user limited owner.'
}
function Test-TaskAction($task) {
  return ($task.Actions.Count -eq 1 -and $task.Actions[0].Execute -eq $binary -and
    $task.Actions[0].Arguments -eq ('serve --config "' + $config + '"'))
}
if ($oldTask -and !(Test-TaskAction $oldTask)) {
  throw 'Existing task does not belong to this installer.'
}
# Restore the original principal while the task is disabled. Return a truthful
# readback state, never permission to re-enable an unverified previous writer.
function Restore-InteractiveTaskPrincipal($previousPrincipal) {
  try {
    Set-ScheduledTask -TaskName $taskName -TaskPath '\' -Principal $previousPrincipal | Out-Null
  } catch {
    # A failed scheduler call may still have changed the task; verify readback.
  }
  try {
    Disable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
    Stop-ScheduledTask -TaskName $taskName -TaskPath '\'
    $restored = Get-ScheduledTask -TaskName $taskName -TaskPath '\'
  } catch { return 'unconfirmed' }
  if (!$restored -or $restored.State -ne 'Disabled') { return 'unconfirmed' }
  if ((Test-TaskOwner $restored) -and (Test-TaskAction $restored) -and $restored.Principal.LogonType -eq 'Interactive') {
    return 'restored'
  }
  return 'disabled'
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
# Replace the binary transactionally, never re-register an existing task.
function Get-JournalSignature {
  $dir = Join-Path (Split-Path $config) 'history'
  if (!(Test-Path -LiteralPath $dir)) { return '' }
  $entries = @(Get-ChildItem -LiteralPath $dir -Filter *.journal -File | Sort-Object Name)
  $parts = foreach ($file in $entries) {
    $stream = [IO.File]::Open($file.FullName, 'Open', 'Read', 'ReadWrite')
    try {
      $header = New-Object byte[] 6
      [void]$stream.Read($header, 0, 6)
      $file.Name + ':' + [BitConverter]::ToString($header)
    } finally { $stream.Dispose() }
  }
  return ($parts -join ';')
}
$oldSignature = Get-JournalSignature
$wasRunning = $oldTask -and $oldTask.State -eq 'Running'
$staged = "$binary.new"
$previous = "$binary.rollback.$([guid]::NewGuid())"
$installed = $false
$disabled = $false
$completed = $false
$principalMigrationAttempted = $false
$principalMigrationVerified = $false
Copy-Item -LiteralPath $candidate -Destination $staged -Force
if (Test-Path -LiteralPath $binary) { Copy-Item -LiteralPath $binary -Destination $previous }
try {
  if ($oldTask) {
    Disable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
    $disabled = $true
    Stop-ScheduledTask -TaskName $taskName -TaskPath '\'
    if ($oldTask.Principal.LogonType -eq 'Interactive') {
      # Migrate only the principal, preserving the existing action, triggers and settings.
      # S4U runs in a noninteractive session without storing an account password.
      $principal = New-ScheduledTaskPrincipal -UserId $owner.Name -LogonType S4U -RunLevel Limited
      $principalMigrationAttempted = $true
      Set-ScheduledTask -TaskName $taskName -TaskPath '\' -Principal $principal | Out-Null
      $migrated = Get-ScheduledTask -TaskName $taskName -TaskPath '\'
      if ($migrated.State -ne 'Disabled') {
        Disable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
        Stop-ScheduledTask -TaskName $taskName -TaskPath '\'
        $migrated = Get-ScheduledTask -TaskName $taskName -TaskPath '\'
      }
      if (!(Test-TaskOwner $migrated) -or !(Test-TaskAction $migrated) -or $migrated.Principal.LogonType -ne 'S4U' -or $migrated.State -ne 'Disabled') {
        throw 'Recorder background task principal migration could not be verified.'
      }
      $principalMigrationVerified = $true
    }
  }
  if (Test-Path -LiteralPath $binary) { [IO.File]::Replace($staged, $binary, [NullString]::Value) }
  else { Move-Item -LiteralPath $staged -Destination $binary }
  $installed = $true
  if ($disabled) {
    Enable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
    $disabled = $false
  }
  if (!$oldTask) {
    $account = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
    $action = New-ScheduledTaskAction -Execute $binary -Argument ('serve --config "' + $config + '"')
    $logon = New-ScheduledTaskTrigger -AtLogOn -User $account
    $repeat = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(5) -RepetitionInterval (New-TimeSpan -Minutes 5)
    $principal = New-ScheduledTaskPrincipal -UserId $account -LogonType S4U -RunLevel Limited
    $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -StartWhenAvailable
    Register-ScheduledTask -TaskName $taskName -TaskPath '\' -Action $action -Trigger @($logon,$repeat) -Principal $principal -Settings $settings | Out-Null
  }
  Start-ScheduledTask -TaskName $taskName -TaskPath '\'
  for ($i = 0; $i -lt 15; $i++) {
    $result = & $binary status --config $config 2>$null
    if ($LASTEXITCODE -eq 0) { $completed = $true; $result; exit 0 }
    Start-Sleep -Seconds 4
  }
  $result = & $binary status --config $config 2>$null
  if ($LASTEXITCODE -eq 0) { $completed = $true; $result; exit 0 }
  # A healthy Recorder process with unreachable Controllers is not a broken upgrade.
  try { $operational = ($result | ConvertFrom-Json).operational } catch { $operational = $false }
  if ($operational -eq $true) { $completed = $true; $result; exit 3 }
  throw 'Recorder failed to start or persist observations.'
} catch {
  if ($oldTask -and (Test-Path -LiteralPath $previous)) {
    Disable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
    $disabled = $true
    Stop-ScheduledTask -TaskName $taskName -TaskPath '\'
    if ($installed) { [IO.File]::Replace($previous, $binary, [NullString]::Value); $installed = $false }
    $principalRollback = 'restored'
    if ($principalMigrationAttempted) {
      $principalRollback = Restore-InteractiveTaskPrincipal $oldTask.Principal
      if ($principalRollback -ne 'restored') {
        $phase = if ($principalMigrationVerified) { 'background startup' } else { 'principal migration' }
        if ($principalRollback -eq 'disabled') {
          Write-Warning "Recorder $phase failed; previous principal could not be verified. Task remains disabled."
        } else {
          Write-Warning "Recorder $phase failed; previous principal and disabled state could not be confirmed. Inspect the task before restarting."
        }
      }
    }
    # A signature read error is not permission to re-enable the old writer.
    $disabled = $false
    try { $compatible = (Get-JournalSignature) -eq $oldSignature } catch {
      $compatible = $false
      Write-Warning 'Unable to read journal format; previous writer will remain disabled.'
    }
    if (!$compatible) {
      # Do not re-enable the old task's repeat trigger on a changed format.
      $disabled = $false
      if ($principalRollback -eq 'unconfirmed') {
        Write-Warning 'Journal format changed; do not restart the previous binary. Task disabled state could not be confirmed.'
      } else {
        Write-Warning 'Journal format changed; previous binary restored but task remains disabled. Reconcile retained history offline.'
      }
    } elseif ($principalRollback -eq 'restored') {
      Enable-ScheduledTask -TaskName $taskName -TaskPath '\' | Out-Null
      $disabled = $false
      if ($wasRunning) { Start-ScheduledTask -TaskName $taskName -TaskPath '\' }
    }
  }
  throw
} finally {
  Remove-Item -LiteralPath $staged -ErrorAction SilentlyContinue
  if (!$installed -or $completed) { Remove-Item -LiteralPath $previous -ErrorAction SilentlyContinue }
  elseif (Test-Path -LiteralPath $previous) { Write-Warning "Rollback incomplete; retained previous executable at $previous" }
  if ($disabled) { Write-Warning "Task left disabled because rollback could not be completed." }
}
