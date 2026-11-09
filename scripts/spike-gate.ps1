<#
.SYNOPSIS
Runs the M0 spike gate against a built dotarec.exe and prints the numbers docs/M0-spike.md records.

.DESCRIPTION
Exercises the real app. Each window cycle posts the same message the tray icon sends on a left click,
waits for the renderer to report in through the log (so a blank window fails), then posts WM_CLOSE
(what the title bar's X sends) and times how long the window's msedgewebview2.exe processes take to
exit. The tray menu's Open and Quit are driven by their command ids. Launch, idle and close numbers
are checked against the targets; the exit code is 1 if any fail.

A physical click on the icon and the popup menu's appearance are not covered, and the NSIS install
and uninstall are checked by hand: see docs/M0-spike.md.

Run it with no other dotarec.exe running. It clears this app's toast history and leaves the log in
place. Other WebView2 apps on the machine are ignored: only processes under dotarec.exe count.

.PARAMETER Exe
The build to test. Default: bin\dotarec.exe.

.PARAMETER Cycles
How many open and close cycles to run. Default: 5.

.PARAMETER IdleSeconds
How long to wait after the last close before the final idle measurement. Default: 15.

.EXAMPLE
powershell -NoProfile -File scripts/spike-gate.ps1
#>
param(
  [string]$Exe = 'bin\dotarec.exe',
  [int]$Cycles = 5,
  [int]$IdleSeconds = 15
)

$ErrorActionPreference = 'Stop'

Add-Type @'
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using System.Text;

public static class Win32 {
  public delegate bool EnumWindowsProc(IntPtr hwnd, IntPtr lParam);

  [DllImport("user32.dll")] static extern bool EnumWindows(EnumWindowsProc callback, IntPtr lParam);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr hwnd, out uint pid);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr hwnd);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr hwnd, StringBuilder name, int size);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern IntPtr FindWindowEx(IntPtr parent, IntPtr after, string cls, string title);
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr hwnd, uint msg, IntPtr wParam, IntPtr lParam);

  static readonly IntPtr HWND_MESSAGE = new IntPtr(-3);

  static uint OwnerOf(IntPtr hwnd) {
    uint pid;
    GetWindowThreadProcessId(hwnd, out pid);
    return pid;
  }

  public static IntPtr[] MessageWindows(uint pid, string cls) {
    var found = new List<IntPtr>();
    var hwnd = IntPtr.Zero;
    while ((hwnd = FindWindowEx(HWND_MESSAGE, hwnd, cls, null)) != IntPtr.Zero) {
      if (OwnerOf(hwnd) == pid) found.Add(hwnd);
    }
    return found.ToArray();
  }

  public static IntPtr VisibleWindow(uint pid, string cls) {
    var result = IntPtr.Zero;
    EnumWindows((hwnd, _) => {
      var name = new StringBuilder(256);
      GetClassName(hwnd, name, name.Capacity);
      if (OwnerOf(hwnd) == pid && IsWindowVisible(hwnd) && name.ToString() == cls) {
        result = hwnd;
        return false;
      }
      return true;
    }, IntPtr.Zero);
    return result;
  }
}
'@

$windowClass = 'DotarecGoWindow'    # internal/shell's windowClass
$productName = 'Dota 2 Recorder (Go)'
$logPath = Join-Path $env:APPDATA 'dota-recorder-go\log\dotarec.log'
$WM_CLOSE = 0x0010
$WM_COMMAND = 0x0111
$WM_LBUTTONUP = 0x0202
$WM_TRAY = 0x0401                   # WM_USER + 1, Wails' tray callback message
# Wails numbers a tray menu's items from WM_APP + 1024, counting separators: Open, separator, Quit.
$menuOpen = 0x8401
$menuQuit = 0x8403
$targetIdleMB = 30
$targetLaunchMs = 500
$targetCloseSeconds = 5

$script:failures = 0
function Report($name, [bool]$passed, $detail) {
  if (-not $passed) { $script:failures++ }
  Write-Output ("[{0}] {1}: {2}" -f $(if ($passed) { 'PASS' } else { 'FAIL' }), $name, $detail)
}

function Get-Tree([int]$rootId) {
  $all = @(Get-CimInstance Win32_Process)
  $ids = @($rootId)
  do {
    $before = $ids.Count
    foreach ($p in $all) {
      if (($ids -contains $p.ParentProcessId) -and -not ($ids -contains $p.ProcessId)) { $ids += $p.ProcessId }
    }
  } while ($ids.Count -ne $before)
  return @($all | Where-Object { $ids -contains $_.ProcessId })
}

function Get-WebviewCount([int]$rootId) {
  return @(Get-Tree $rootId | Where-Object { $_.Name -eq 'msedgewebview2.exe' }).Count
}

# Under an hour-long idle Windows trims a process anyway; this is the state right after the window
# closes, which is the worst case the target has to hold for.

function Wait-Until([scriptblock]$condition, [double]$timeoutSeconds) {
  $clock = [Diagnostics.Stopwatch]::StartNew()
  while ($clock.Elapsed.TotalSeconds -lt $timeoutSeconds) {
    if (& $condition) { return $clock.Elapsed.TotalSeconds }
    Start-Sleep -Milliseconds 50
  }
  return $null
}

function Get-LogLines() {
  if (-not (Test-Path $logPath)) { return @() }
  # The app holds the file open for writing, so it has to be opened with shared access.
  $stream = [IO.File]::Open($logPath, 'Open', 'Read', 'ReadWrite,Delete')
  try {
    $reader = New-Object IO.StreamReader $stream
    return @($reader.ReadToEnd() -split "`r?`n")
  } finally {
    $stream.Dispose()
  }
}

function Get-LogCount([string]$message) {
  return @(Get-LogLines | Where-Object { $_ -like "*$message*" }).Count
}

function Get-IdleFootprint([int]$rootId) {
  $tree = @(Get-Tree $rootId)   # @() because PowerShell unrolls a one-element array on return
  return [pscustomobject]@{
    Processes = $tree.Count
    WorkingSetMB = [math]::Round((($tree | Measure-Object WorkingSetSize -Sum).Sum) / 1MB, 1)
    CommitMB = [math]::Round((($tree | Measure-Object PrivatePageCount -Sum).Sum) / 1MB, 1)
    Webviews = @($tree | Where-Object { $_.Name -eq 'msedgewebview2.exe' }).Count
  }
}

function Start-App([string[]]$arguments) {
  $process = Start-Process -FilePath (Resolve-Path $Exe).Path -ArgumentList $arguments -PassThru
  # Windows PowerShell only keeps ExitCode if the handle was touched while the process was alive.
  [void]$process.Handle
  return $process
}

# Waits for a window opened by a tray action to finish loading, closes it, and returns how many
# seconds its WebView2 processes took to exit, or a string saying what went wrong.
function Test-OpenAndClose([int]$rootId, [scriptblock]$open, [ref]$webviews, [bool]$measureOpen) {
  $rendered = Get-LogCount 'shell: renderer loaded'
  & $open
  if ($null -eq (Wait-Until { (Get-LogCount 'shell: renderer loaded') -gt $rendered } 20)) {
    return 'the renderer never reported in'
  }
  # Wails shows the window when navigation completes, a moment after the page's scripts first run.
  if ($null -eq (Wait-Until { [Win32]::VisibleWindow([uint32]$rootId, $windowClass) -ne [IntPtr]::Zero } 10)) {
    return 'the renderer loaded but no window became visible'
  }
  $window = [Win32]::VisibleWindow([uint32]$rootId, $windowClass)
  $webviews.Value = Get-WebviewCount $rootId
  if ($measureOpen) {
    Start-Sleep -Seconds 3
    $script:openFootprint = Get-IdleFootprint $rootId
  }
  [void][Win32]::PostMessage($window, $WM_CLOSE, [IntPtr]::Zero, [IntPtr]::Zero)
  $gone = Wait-Until { (Get-WebviewCount $rootId) -eq 0 } 20
  if ($null -eq $gone) {
    return ('{0} msedgewebview2.exe still running 20 s after close' -f (Get-WebviewCount $rootId))
  }
  return $gone
}

function Stop-App($app) {
  Stop-Process -Id $app.Id -Force
  $app.WaitForExit()
}

if (Get-Process dotarec -ErrorAction SilentlyContinue) {
  throw 'dotarec.exe is already running. Close it first: the app is single-instance.'
}

[void][Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime]
$toastHistory = [Windows.UI.Notifications.ToastNotificationManager]::History
$toastHistory.Clear($productName)

# Launch to tray: the log's own timestamp against the moment just before the process was started.
$launches = @()
foreach ($attempt in 1..3) {
  $trayLines = Get-LogCount 'shell: tray ready'
  $started = Get-Date
  $app = Start-App @('--hidden')
  if ($null -eq (Wait-Until { (Get-LogCount 'shell: tray ready') -gt $trayLines } 10)) {
    throw 'The tray never came up: nothing in the log after 10 seconds.'
  }
  $line = @(Get-LogLines | Where-Object { $_ -like '*shell: tray ready*' })[-1]
  if ($line -notmatch 'time=(\S+)') { throw "Unexpected log line: $line" }
  $launches += [math]::Round(([DateTimeOffset]::Parse($Matches[1]) - [DateTimeOffset]$started).TotalMilliseconds)
  if ($attempt -lt 3) {
    Stop-App $app
    Start-Sleep -Milliseconds 300
  }
}
$slowest = ($launches | Measure-Object -Maximum).Maximum
Report 'launch to tray icon' ($slowest -lt $targetLaunchMs) ("{0} ms, target under {1} ms" -f ($launches -join ' / '), $targetLaunchMs)

Start-Sleep -Seconds 5
$fresh = Get-IdleFootprint $app.Id
Report 'idle, never opened' (($fresh.WorkingSetMB -lt $targetIdleMB) -and ($fresh.Processes -eq 1)) `
  ("{0} MB working set, {1} MB commit, {2} process(es), target under {3} MB and 1 process" -f $fresh.WorkingSetMB, $fresh.CommitMB, $fresh.Processes, $targetIdleMB)

$trayWindows = [Win32]::MessageWindows([uint32]$app.Id, $windowClass)
if ($trayWindows.Count -eq 0) { throw 'Could not find the tray message window.' }

function Send-TrayMessage([uint32]$message, [int64]$wParam, [int64]$lParam) {
  foreach ($hwnd in $trayWindows) {
    [void][Win32]::PostMessage($hwnd, $message, [IntPtr]$wParam, [IntPtr]$lParam)
  }
}

$closeTimes = @()
$script:openFootprint = $null
foreach ($cycle in 1..$Cycles) {
  $webviews = 0
  $result = Test-OpenAndClose $app.Id { Send-TrayMessage $WM_TRAY 0 $WM_LBUTTONUP } ([ref]$webviews) ($cycle -eq 1)
  if ($result -is [string]) {
    Report "cycle $cycle" $false $result
    continue
  }
  $closeTimes += $result
  $alive = -not $app.HasExited
  Report "cycle $cycle" (($webviews -gt 0) -and $alive -and ($result -lt $targetCloseSeconds)) `
    ("opened with {0} WebView2 processes, all gone {1:N2} s after close, app {2}" -f $webviews, $result, $(if ($alive) { 'still running' } else { 'EXITED' }))
}
Report 'reopen from the tray' ($closeTimes.Count -eq $Cycles) ("{0} of {1} cycles completed" -f $closeTimes.Count, $Cycles)

if ($script:openFootprint) {
  $open = $script:openFootprint
  Write-Output ("[INFO] window open: {0} MB working set, {1} MB commit, {2} process(es)" -f $open.WorkingSetMB, $open.CommitMB, $open.Processes)
}

$webviews = 0
$result = Test-OpenAndClose $app.Id { Send-TrayMessage $WM_COMMAND $menuOpen 0 } ([ref]$webviews) $false
if ($result -is [string]) {
  Report 'tray menu: Open' $false $result
} else {
  Report 'tray menu: Open' ($webviews -gt 0) ("opened with {0} WebView2 processes, all gone {1:N2} s after close" -f $webviews, $result)
}

$toasts = $toastHistory.GetHistory($productName).Count
Report 'tray hint toast' ($toasts -eq 1) ("{0} toast(s) in Windows' notification history, expected exactly 1 across {1} closes" -f $toasts, ($Cycles + 1))

Start-Sleep -Seconds $IdleSeconds
$after = Get-IdleFootprint $app.Id
Report 'idle, after the window closed' (($after.WorkingSetMB -lt $targetIdleMB) -and ($after.Processes -eq 1)) `
  ("{0} MB working set, {1} MB commit, {2} process(es), {3} WebView2, {4} s after the last close" -f $after.WorkingSetMB, $after.CommitMB, $after.Processes, $after.Webviews, $IdleSeconds)

Send-TrayMessage $WM_COMMAND $menuQuit 0
$quit = Wait-Until { $app.HasExited } 10
if ($null -eq $quit) {
  Report 'tray menu: Quit' $false 'the app was still running 10 s later'
  Stop-App $app
} else {
  $ports = @(Get-NetTCPConnection -State Listen -LocalPort 3323, 3324 -ErrorAction SilentlyContinue).Count
  Report 'tray menu: Quit' (($app.ExitCode -eq 0) -and ($ports -eq 0)) `
    ("exited in {0:N2} s with code {1}, {2} of the app's ports still listening" -f $quit, $app.ExitCode, $ports)
}
Write-Output ''
if ($script:failures -gt 0) {
  Write-Output "$($script:failures) check(s) FAILED."
  exit 1
}
Write-Output 'All checks passed.'
