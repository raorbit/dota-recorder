; Compiled and run by installer_windows_test.go. It reads its command line with the macro the real
; installer uses and writes what the macro decided into result.txt beside itself. It installs
; nothing and quits in .onInit, before any window exists.

Unicode true

!include "LogicLib.nsh"
!include "FileFunc.nsh"
!include "..\update-args.nsh"

Name "update-args-probe"
OutFile "${OUT}"
RequestExecutionLevel user

Function .onInit
  !insertmacro ReadUpdateArgs
  FileOpen $0 "$EXEDIR\result.txt" w
  FileWrite $0 "update=$StartedAsUpdate start=$StartAppAfter"
  FileClose $0
  SetErrorLevel 0
  Quit
FunctionEnd

Section
SectionEnd
