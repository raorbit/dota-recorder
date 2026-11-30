; Compiled and run by legacy_windows_test.go. It takes over a made-up 0.1.x install with the macros
; the real installer uses, and writes what they decided into result.txt beside itself. It installs
; nothing and quits in .onInit, before any window exists.
;
; Nothing in it is real. The test names every registry key on the makensis command line, keys of its
; own under HKCU that it writes before each run and deletes after; the "0.1.x" it removes is a folder
; in the test's temp folder, whose uninstaller is a stand-in the test wrote; the app it waits for has
; a stand-in's image name; and the Desktop and Start menu are two folders beside the probe. The
; installer's own values are in installer.nsi, and legacy-install.nsh won't compile without these.

Unicode true

!include "LogicLib.nsh"

!ifndef LEGACY_INSTALL_KEY
  !error "pass -DLEGACY_INSTALL_KEY=<a test key under HKCU>"
!endif
!ifndef RUN_KEY
  !error "pass -DRUN_KEY=<a test key under HKCU>"
!endif
!ifndef RUN_APPROVED_KEY
  !error "pass -DRUN_APPROVED_KEY=<a test key under HKCU>"
!endif
!ifndef LEGACY_EXE
  !error "pass -DLEGACY_EXE=<the image name of the test's stand-in>"
!endif
!ifndef LEGACY_MACHINE_INSTALL_KEY
  !error "pass -DLEGACY_MACHINE_INSTALL_KEY=<a test key under HKCU>"
!endif
!define DEFAULT_INSTALL_DIR "$EXEDIR\Dota 2 Recorder"
; Not the real name, "Uninstall Dota 2 Recorder.exe". The stand-in is started where it is for an
; install made for everyone, and Windows asks for administrator rights before it starts a program
; with "install" in its name that carries no manifest, on the screen of whoever runs the tests.
!define LEGACY_UNINSTALLER "Remove Dota 2 Recorder.exe"
; An install made for everyone, as far as a test can have one: its key under HKCU, where a test can
; write, its folder and the shared Desktop beside the probe, and its uninstaller started with "open",
; so that nothing here ever asks for administrator rights.
!define LEGACY_MACHINE_ROOT HKCU
!define LEGACY_MACHINE_DIR "$EXEDIR\Program Files\Dota 2 Recorder"
!define LEGACY_MACHINE_DESKTOP_DIR "$EXEDIR\public desktop"
!define LEGACY_ELEVATE_VERB "open"
!define LEGACY_SHORTCUT "Dota 2 Recorder"
!define LEGACY_DESKTOP_DIR "$EXEDIR\desktop"
!define LEGACY_STARTMENU_DIR "$EXEDIR\start menu"
!define LEGACY_RUN_VALUE "dev.dotarec.recorder"
!define LEGACY_RUN_VALUE_OLD "electron.app.Dota 2 Recorder"
!include "..\running-app.nsh"
!include "..\legacy-install.nsh"

Name "legacy-install-probe"
OutFile "${OUT}"
RequestExecutionLevel user
InstallDir "${DEFAULT_INSTALL_DIR}"

Function .onInit
  !insertmacro InstallWhereLegacyIs
  !insertmacro TakeOverLegacyInstall
  FileOpen $9 "$EXEDIR\result.txt" w
  FileWrite $9 "dir=$INSTDIR|legacy=$LegacyDir|machine=$LegacyMachineDir|code=$LegacyUninstallCode|desktop=$LegacyHadDesktopLink"
  FileClose $9
  SetErrorLevel 0
  Quit
FunctionEnd

Section
SectionEnd
