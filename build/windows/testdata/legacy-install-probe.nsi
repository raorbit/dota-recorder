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
!ifndef NOTIFY_SETTINGS_KEY
  !error "pass -DNOTIFY_SETTINGS_KEY=<a test key under HKCU>"
!endif
!ifndef LEGACY_EXE
  !error "pass -DLEGACY_EXE=<the image name of the test's stand-in>"
!endif
!ifndef LEGACY_MACHINE_INSTALL_KEY
  !error "pass -DLEGACY_MACHINE_INSTALL_KEY=<a test key under HKCU>"
!endif
!ifndef LEGACY_MACHINE_UNINSTALL_KEY
  !error "pass -DLEGACY_MACHINE_UNINSTALL_KEY=<a test key under HKCU>"
!endif
!define DEFAULT_INSTALL_DIR "$EXEDIR\Dota 2 Recorder"
; Not the real name, "Uninstall Dota 2 Recorder.exe". Windows asks for administrator rights before
; it starts a program with "install" in its name that carries no manifest, on the screen of whoever
; runs the tests, and the stand-in carries none.
!define LEGACY_UNINSTALLER "Remove Dota 2 Recorder.exe"
; An install made for everyone, as far as a test can have one: its keys under HKCU, where a test can
; write, its folder and the shared Desktop and Start menu beside the probe, and the cmd that removes
; it started with "open", so that nothing here ever asks for administrator rights. The real installer
; names the folder and the shortcuts for that cmd from the Windows folder; here they are the same
; folders as everywhere else in the probe.
!ifndef REAL_MACHINE_NAME
  !define LEGACY_MACHINE_ROOT HKCU
  !define LEGACY_MACHINE_LEAF "Dota 2 Recorder"
  !define LEGACY_MACHINE_PARENT_IN_CMD "$EXEDIR\Program Files"
  !define LEGACY_MACHINE_DIR "${LEGACY_MACHINE_PARENT_IN_CMD}\${LEGACY_MACHINE_LEAF}"
  !define LEGACY_MACHINE_DIR_IN_CMD "${LEGACY_MACHINE_DIR}"
  !define LEGACY_MACHINE_DESKTOP_DIR "$EXEDIR\public desktop"
  !define LEGACY_MACHINE_DESKTOP_LINK_IN_CMD "$EXEDIR\public desktop\Dota 2 Recorder.lnk"
  !define LEGACY_MACHINE_STARTMENU_LINK_IN_CMD "$EXEDIR\public start menu\Dota 2 Recorder.lnk"
  !ifndef LEGACY_ELEVATE_VERB
    !define LEGACY_ELEVATE_VERB "open"
  !endif
  !define LEGACY_SHORTCUT "Dota 2 Recorder"
!else
  ; For the one test that runs with administrator rights, a build runner's: the registry root, the
  ; folders and the verb installer.nsi itself has, each written as it is there, with a name of the
  ; test's own where the installer has "Dota 2 Recorder". The keys are still the test's.
  !define LEGACY_MACHINE_ROOT HKLM
  !define LEGACY_MACHINE_LEAF "${REAL_MACHINE_NAME}"
  !define LEGACY_MACHINE_PARENT_IN_CMD "$WINDIR\..\Program Files"
  !define LEGACY_MACHINE_DIR "$PROGRAMFILES64\${LEGACY_MACHINE_LEAF}"
  !define LEGACY_MACHINE_DIR_IN_CMD "${LEGACY_MACHINE_PARENT_IN_CMD}\${LEGACY_MACHINE_LEAF}"
  !define LEGACY_MACHINE_DESKTOP_DIR "$DESKTOP"
  !define LEGACY_MACHINE_DESKTOP_LINK_IN_CMD "$WINDIR\..\Users\Public\Desktop\${REAL_MACHINE_NAME}.lnk"
  !define LEGACY_MACHINE_STARTMENU_LINK_IN_CMD "$WINDIR\..\ProgramData\Microsoft\Windows\Start Menu\Programs\${REAL_MACHINE_NAME}.lnk"
  !define LEGACY_ELEVATE_VERB "runas"
  !define LEGACY_SHORTCUT "${REAL_MACHINE_NAME}"
!endif
!define LEGACY_DESKTOP_DIR "$EXEDIR\desktop"
!define LEGACY_STARTMENU_DIR "$EXEDIR\start menu"
!define LEGACY_RUN_VALUE "dev.dotarec.recorder"
!define LEGACY_RUN_VALUE_OLD "electron.app.Dota 2 Recorder"
!define RUN_VALUE "Dota 2 Recorder"
!define LEGACY_APP_ID "dev.dotarec.recorder"
!define APP_ID "Dota 2 Recorder"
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
  FileWrite $9 "dir=$INSTDIR|legacy=$LegacyDir|machine=$LegacyMachineDir|left=$LegacyMachineLeft|code=$LegacyUninstallCode|desktop=$LegacyHadDesktopLink"
  FileClose $9
  SetErrorLevel 0
  Quit
FunctionEnd

Section
SectionEnd
