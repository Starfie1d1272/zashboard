# Native PowerShell regression: execute only installer functions with a synthetic
# scheduler. No live ScheduledTasks cmdlet is called.
$ErrorActionPreference = 'Stop'
$tokens = $null; $parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile(
  (Join-Path $PSScriptRoot 'install.ps1'), [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count) { throw 'Installer syntax is invalid.' }
foreach ($name in @('Test-TaskOwner','Test-TaskAction','Restore-InteractiveTaskPrincipal')) {
  $fn = $ast.Find({ param($node)
    $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $name
  }, $true)
  if (!$fn) { throw "Missing installer function: $name" }
  . ([scriptblock]::Create($fn.Extent.Text))
}
$owner = [System.Security.Principal.WindowsIdentity]::GetCurrent()
$taskName = 'Fixture Recorder'
$binary = 'C:\fixture\recorder.exe'
$config = 'C:\fixture\config.json'
$oldPrincipal = [PSCustomObject]@{UserId=$owner.User.Value;LogonType='Interactive';RunLevel='Limited'}
function Set-ScheduledTask {
  param($TaskName,$TaskPath,$Principal)
  if ($TaskName -ne $script:taskName -or $TaskPath -ne '\') { throw 'Wrong fixture task' }
  if ($script:mode -eq 'set-fails') { throw 'Synthetic principal restore failure' }
  $script:fixture.Principal = $Principal
  $script:fixture.State = 'Ready' # Simulate a scheduler re-enable during migration.
}
function Disable-ScheduledTask {
  param($TaskName,$TaskPath)
  if ($script:mode -eq 'disable-fails') { throw 'Synthetic disable failure' }
  $script:fixture.State = 'Disabled'
}
function Stop-ScheduledTask {
  param($TaskName,$TaskPath)
  $script:stopCalled = $true
}
function Get-ScheduledTask {
  param($TaskName,$TaskPath)
  $script:fixture
}
foreach ($case in @(
  @{Mode='restore';Expected='restored'},
  @{Mode='set-fails';Expected='disabled'},
  @{Mode='wrong-action';Expected='disabled'},
  @{Mode='disable-fails';Expected='unconfirmed'}
)) {
  $script:mode = $case.Mode
  $script:stopCalled = $false
  $exe = if ($case.Mode -eq 'wrong-action') { 'C:\fixture\foreign.exe' } else { $binary }
  $script:fixture = [PSCustomObject]@{
    Principal = [PSCustomObject]@{UserId=$owner.User.Value;LogonType='S4U';RunLevel='Limited'}
    Actions = @([PSCustomObject]@{Execute=$exe;Arguments=('serve --config "' + $config + '"')})
    State = 'Disabled'
  }
  $result = Restore-InteractiveTaskPrincipal $oldPrincipal
  if ($result -ne $case.Expected) { throw "Expected $($case.Expected) for $($case.Mode), got $result" }
  if ($result -ne 'unconfirmed' -and ($script:fixture.State -ne 'Disabled' -or !$script:stopCalled)) {
    throw 'Rollback did not leave fixture task stopped and disabled.'
  }
  if ($result -eq 'restored' -and $script:fixture.Principal.LogonType -ne 'Interactive') {
    throw 'Rollback did not restore the previous Interactive principal.'
  }
}
'Windows Recorder principal rollback fixture passed'
