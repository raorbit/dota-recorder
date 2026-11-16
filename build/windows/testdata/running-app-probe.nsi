; Compiled and run by installer_windows_test.go, with PRODUCT_EXE naming a stand-in the test starts. It
; looks for the stand-in with the macro the real installer uses to find the app, ends it with the one
; the installer ends the app with, and writes what happened into result.txt beside itself. It installs
; nothing and quits in .onInit, before any window exists.

Unicode true

!include "LogicLib.nsh"
!include "..\running-app.nsh"

Name "running-app-probe"
OutFile "${OUT}"
RequestExecutionLevel user

Function .onInit
  !insertmacro FindRunningApp
  ${If} $0 == 0
    !insertmacro EndRunningApp "/F"
    StrCpy $5 "found, taskkill exited $0"
  ${Else}
    StrCpy $5 "not found"
  ${EndIf}
  FileOpen $9 "$EXEDIR\result.txt" w
  FileWrite $9 $5
  FileClose $9
  SetErrorLevel 0
  Quit
FunctionEnd

Section
SectionEnd
