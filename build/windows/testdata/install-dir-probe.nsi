; Compiled and run by installer_windows_test.go. It decides, with the macro the real installer uses,
; whether it may install into $INSTDIR (the folder /D= names, else the one its uninstall key names,
; else the default one beside it), and writes that into result.txt beside itself. It installs nothing
; and quits in .onInit, before any window exists.
;
; The test names the uninstall key and 0.1.x's install key on the makensis command line: keys of its
; own under HKCU, never the real ones, which the test writes before each run and deletes after.

Unicode true

!include "LogicLib.nsh"

!ifndef UNINSTALL_KEY
  !error "pass -DUNINSTALL_KEY=<a test key under HKCU>"
!endif
!ifndef LEGACY_INSTALL_KEY
  !error "pass -DLEGACY_INSTALL_KEY=<a test key under HKCU>"
!endif
!define PRODUCT_EXE "dotarec.exe"
!define DEFAULT_INSTALL_DIR "$EXEDIR\Dota 2 Recorder"
!include "..\install-dir.nsh"

Name "install-dir-probe"
OutFile "${OUT}"
RequestExecutionLevel user
InstallDir "${DEFAULT_INSTALL_DIR}"
InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"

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
