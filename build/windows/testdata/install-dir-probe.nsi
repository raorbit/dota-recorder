; Compiled and run by installer_windows_test.go. It decides, with the macro the real installer uses,
; whether it may install into $INSTDIR (the folder /D= names, or the default one beside it), and
; writes that into result.txt beside itself. It installs nothing and quits in .onInit, before any
; window exists.

Unicode true

!include "LogicLib.nsh"

!define PRODUCT_EXE "dotarec.exe"
!define DEFAULT_INSTALL_DIR "$EXEDIR\dota-recorder-go"
!include "..\install-dir.nsh"

Name "install-dir-probe"
OutFile "${OUT}"
RequestExecutionLevel user
InstallDir "${DEFAULT_INSTALL_DIR}"

Function .onInit
  !insertmacro CheckInstallDir
  FileOpen $0 "$EXEDIR\result.txt" w
  FileWrite $0 "usable=$InstallDirUsable"
  FileClose $0
  SetErrorLevel 0
  Quit
FunctionEnd

Section
SectionEnd
