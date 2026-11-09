<#
.SYNOPSIS
Prints the memory footprint of a running Dota 2 Recorder (Go), process by process.

.DESCRIPTION
Walks the process tree under the app's main process -- dotarec.exe, the WebView2 processes it hosts
while the window is open (msedgewebview2.exe: the browser process and its renderer / GPU / utility
helpers) and, while Dota runs, obs64 and ffmpeg -- and prints each one's working set (what Task
Manager's Memory column shows), private commit, thread count and role, plus totals and the number
of WebView2 processes still alive. Read-only: it never touches the processes.

Working set is what the user feels; commit is what the processes have asked for. A long-idle
process's working set shrinks as Windows trims it, so compare like with like (fresh vs fresh, or
idle-for-hours vs idle-for-hours).

.PARAMETER ProcessName
Image name (without .exe) of the app's main process. Default: dotarec, the Go app. Use
'Dota 2 Recorder' to measure an installed 0.1.x for comparison (its Electron helpers and javaw core
are recognised too).

.EXAMPLE
powershell -NoProfile -File scripts/measure-footprint.ps1

.EXAMPLE
powershell -NoProfile -File scripts/measure-footprint.ps1 -ProcessName 'Dota 2 Recorder'
#>
param(
  [string]$ProcessName = 'dotarec'
)

$all = Get-CimInstance Win32_Process

# Chromium-style helpers (Electron's, WebView2's) share their parent's exe name; the main process is
# the one without --type=.
$roots = @($all | Where-Object { $_.Name -eq "$ProcessName.exe" -and $_.CommandLine -notmatch '--type=' })
if ($roots.Count -eq 0) {
  Write-Error "No running '$ProcessName.exe' main process found."
  exit 1
}

function Get-Role($p, $rootId) {
  if ($p.ProcessId -eq $rootId) { return 'main' }
  switch -regex ($p.Name) {
    '^javaw?\.exe$' { return 'jvm core' }
    '^obs64\.exe$'  { return 'obs' }
    '^ffmpeg\.exe$' { return 'ffmpeg' }
  }
  # WebView2 helpers carry the same Chromium switches as Electron's; prefix them so the table says
  # which runtime a renderer or GPU process belongs to.
  $prefix = if ($p.Name -eq 'msedgewebview2.exe') { 'webview2 ' } else { '' }
  if ($p.CommandLine -match '--utility-sub-type=\w+\.mojom\.(\w+)') { return "${prefix}utility ($($Matches[1]))" }
  if ($p.CommandLine -match '--type=([a-z-]+)') { return "$prefix$($Matches[1])" }
  if ($p.Name -eq 'msedgewebview2.exe') { return 'webview2 browser' }
  return $p.Name
}

foreach ($root in $roots) {
  # Collect the whole tree (children of children: the WebView2 browser process hangs off main and
  # its helpers off the browser process; OBS off main; ffmpeg off main while a clip renders).
  $ids = @($root.ProcessId)
  do {
    $before = $ids.Count
    foreach ($p in $all) {
      if (($ids -contains $p.ParentProcessId) -and -not ($ids -contains $p.ProcessId)) { $ids += $p.ProcessId }
    }
  } while ($ids.Count -ne $before)

  # @() keeps $rows an array when the tree is one process, the normal idle state.
  $rows = @($all | Where-Object { $ids -contains $_.ProcessId } | ForEach-Object {
    [pscustomobject]@{
      Role      = Get-Role $_ $root.ProcessId
      PID       = $_.ProcessId
      Name      = $_.Name
      'WS MB'   = [math]::Round($_.WorkingSetSize / 1MB, 1)
      'Commit MB' = [math]::Round($_.PrivatePageCount / 1MB, 1)
      Threads   = $_.ThreadCount
    }
  } | Sort-Object 'WS MB' -Descending)

  $dota = Get-Process dota2 -ErrorAction SilentlyContinue
  Write-Output ("{0} (pid {1}) started {2}; Dota {3}" -f $root.Name, $root.ProcessId,
    (Get-Process -Id $root.ProcessId).StartTime, $(if ($dota) { 'running' } else { 'not running' }))
  $rows | Format-Table -AutoSize | Out-String | Write-Output
  Write-Output ("TOTAL: {0} processes, {1:N1} MB working set, {2:N1} MB commit, {3} threads" -f
    $rows.Count, ($rows | Measure-Object 'WS MB' -Sum).Sum, ($rows | Measure-Object 'Commit MB' -Sum).Sum,
    ($rows | Measure-Object Threads -Sum).Sum)
  # The spike gate: with the window closed this must read 0 within a few seconds.
  $webviews = @($rows | Where-Object { $_.Name -eq 'msedgewebview2.exe' })
  Write-Output ("WebView2: {0} msedgewebview2.exe process(es) under the tree" -f $webviews.Count)
}
