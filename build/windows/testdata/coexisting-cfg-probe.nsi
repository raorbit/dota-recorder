; Compiled and run by legacy_windows_test.go. It removes the coexisting build's cfg from a made-up
; Steam folder with the macro the real installer uses, and writes "done" into result.txt beside
; itself. It installs nothing and quits in .onInit, before any window exists.
;
; The test names the registry key on the makensis command line: a key of its own under HKCU, never
; Steam's real one, whose SteamPath it points at a folder in its temp folder. The machine-wide key is
; left out, so the probe can't reach a real Steam through it.

Unicode true

!include "LogicLib.nsh"

!ifndef STEAM_USER_KEY
  !error "pass -DSTEAM_USER_KEY=<a test key under HKCU>"
!endif
!ifdef STEAM_MACHINE_KEY
  !error "don't pass STEAM_MACHINE_KEY to the probe: it would read where the real Steam is"
!endif
!include "..\coexisting-cfg.nsh"

Name "coexisting-cfg-probe"
OutFile "${OUT}"
RequestExecutionLevel user

Function .onInit
  !insertmacro RemoveCoexistingCfg
  FileOpen $9 "$EXEDIR\result.txt" w
  FileWrite $9 "done"
  FileClose $9
  SetErrorLevel 0
  Quit
FunctionEnd

Section
SectionEnd
