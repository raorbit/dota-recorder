; Taking over an installed 0.1.x.
;
; This app has 0.1.x's identity, so the updater inside a 0.1.x install runs this installer as its next
; version: `--updated /S --force-run`, no /D=, started before 0.1.x has quit. 0.1.x was built with
; electron-builder 26.15.3, every release of it, and what follows is read from that version's NSIS
; templates (app-builder-lib/templates/nsis) and from 0.1.x's own hook, build-resources/installer.nsh.
;
; Where 0.1.x is. Its installer records the folder as InstallLocation under HKCU\Software\<its GUID>,
; a key of its own beside the uninstall key, which holds no InstallLocation at all. The uninstall key
; is the one this installer writes too (same GUID), so InstallDirRegKey finds nothing there on the
; first hand-over and $INSTDIR would be the default folder, though 0.1.x let the user choose another.
; InstallWhereLegacyIs puts that right before any page shows.
;
; What its uninstaller does with `--updated /S`, which is how electron-builder's own installers run
; the old version's uninstaller on every update:
;   - it ends every process whose image is under the install folder, a second after it starts, with
;     PowerShell's Stop-Process: no chance to finish anything. So StopLegacyApp first gives 0.1.x,
;     which is quitting by itself when its updater started this, time to go;
;   - it moves every file out of the install folder and removes the folder, or, when one is in use,
;     puts them all back and exits with 2;
;   - it removes the Desktop and Start-menu shortcuts. They stay only with --keep-shortcuts, which is
;     a flag of its own and is not passed here: they point at "Dota 2 Recorder.exe", which is gone;
;   - it deletes both registry keys, the uninstall key and HKCU\Software\<its GUID>;
;   - it skips 0.1.x's firewall hook, so there is no UAC prompt, and the rule stays. This app wants
;     that rule: same name, same port;
;   - it keeps the data folders. 0.1.x never set electron-builder's deleteAppDataOnUninstall.
; It does not remove the sign-in entry, which Electron wrote and the installer never knew of, so
; RemoveLegacySignIn does.
;
; The uninstaller is copied out of the install folder and run from the copy with _?=, as
; electron-builder does: run in place it would be among the processes it ends, and without _?= it
; would copy itself to a temporary folder and return at once, before anything is removed. The copy's
; name has no "install" in it. Windows refuses to start a program with such a name from a process
; that isn't elevated unless the program carries a manifest saying it needs no elevation. The real
; uninstaller carries one, the stand-in the tests run doesn't, and a name that works for both costs
; nothing.
;
; Only a per-user install is taken over. 0.1.x's installer also offered "anyone who uses this
; computer", which puts the files under Program Files and the keys under HKLM. This installer runs
; without administrator rights and can't remove such an install: FindLegacyInstall doesn't see it,
; and this app is installed for the user beside it.
;
; This lives apart from installer.nsi so that legacy_windows_test.go can compile it into a probe and
; run it against folders, registry keys and an uninstaller of the test's own. That is also why it
; names nothing real itself. Every key, folder and file name it reads, ends or deletes comes from a
; define, installer.nsi holds the real ones, and a script that leaves one out doesn't compile: a
; probe that fell back to the real values would run the real uninstaller of whoever ran the tests.
; Include LogicLib.nsh and running-app.nsh first, and define DEFAULT_INSTALL_DIR and:
;   LEGACY_INSTALL_KEY    the key 0.1.x's installer keeps InstallLocation and ShortcutName under, in HKCU
;   LEGACY_EXE            0.1.x's exe, as its image name
;   LEGACY_UNINSTALLER    its uninstaller's file name
;   LEGACY_SHORTCUT       its shortcuts' name without .lnk, unless the key has another, and what to
;                         call it when asking to close it
;   LEGACY_DESKTOP_DIR    where its Desktop shortcut is
;   LEGACY_STARTMENU_DIR  where its Start-menu shortcut is
;   RUN_KEY               the sign-in entries, in HKCU
;   RUN_APPROVED_KEY      Task Manager's switch for each of them, in HKCU
;   LEGACY_RUN_VALUE      the name of 0.1.x's sign-in entry
;   LEGACY_RUN_VALUE_OLD  the name it had in older versions
!macro RequireLegacyDefine NAME
  !ifndef ${NAME}
    !error "define ${NAME} before including legacy-install.nsh (installer.nsi has the real value; a probe passes one of the test's own)"
  !endif
!macroend
!insertmacro RequireLegacyDefine LEGACY_INSTALL_KEY
!insertmacro RequireLegacyDefine LEGACY_EXE
!insertmacro RequireLegacyDefine LEGACY_UNINSTALLER
!insertmacro RequireLegacyDefine LEGACY_SHORTCUT
!insertmacro RequireLegacyDefine LEGACY_DESKTOP_DIR
!insertmacro RequireLegacyDefine LEGACY_STARTMENU_DIR
!insertmacro RequireLegacyDefine RUN_KEY
!insertmacro RequireLegacyDefine RUN_APPROVED_KEY
!insertmacro RequireLegacyDefine LEGACY_RUN_VALUE
!insertmacro RequireLegacyDefine LEGACY_RUN_VALUE_OLD

; How long 0.1.x gets to quit by itself, and then to close when asked, in half seconds.
!define /ifndef LEGACY_QUIT_WAIT 20
!define /ifndef LEGACY_CLOSE_WAIT 30

; The folder 0.1.x is installed in for this user, or blank.
Var LegacyDir
; 1 when 0.1.x had a shortcut on the Desktop, which its uninstaller removes.
Var LegacyHadDesktopLink
; 0 when 0.1.x is gone or was never there. Anything else: its uninstaller could not remove it, and
; nothing of it has changed.
Var LegacyUninstallCode

; Sets $LegacyDir. Uses $R6.
!macro FindLegacyInstall
  ReadRegStr $LegacyDir HKCU "${LEGACY_INSTALL_KEY}" "InstallLocation"
  ; NSIS keeps $INSTDIR without a trailing \, and the two are compared.
  StrCpy $R6 $LegacyDir 1 -1
  ${If} $R6 == "\"
    StrCpy $LegacyDir $LegacyDir -1
  ${EndIf}
  ClearErrors
!macroend

; For .onInit. With no /D= and no install of this app, $INSTDIR is the default folder: then it
; becomes the folder 0.1.x is in, so the update lands where the app was and the directory page offers
; that folder. A /D= naming the default folder can't be told from none and is treated the same.
!macro InstallWhereLegacyIs
  !insertmacro FindLegacyInstall
  ${If} $LegacyDir != ""
  ${AndIf} $INSTDIR == "${DEFAULT_INSTALL_DIR}"
    StrCpy $INSTDIR $LegacyDir
  ${EndIf}
!macroend

; Waits for 0.1.x to go, and ends it if it doesn't. A silent run is 0.1.x's own updater, which
; started this installer and then quits, so it gets ten seconds to do that by itself. With the pages
; showing the user is asked first, and Cancel leaves everything as it was. Then, as for this app:
; asked to close, given fifteen seconds, and forced. Uses $0 to $3.
!macro StopLegacyApp
  !insertmacro FindRunningExe "${LEGACY_EXE}"
  ${If} $0 == 0
    ${If} ${Silent}
      StrCpy $1 0
      ${Do}
        Sleep 500
        !insertmacro FindRunningExe "${LEGACY_EXE}"
        ${If} $0 != 0
          ${ExitDo}
        ${EndIf}
        IntOp $1 $1 + 1
      ${LoopUntil} $1 >= ${LEGACY_QUIT_WAIT}
    ${Else}
      ${If} ${Cmd} `MessageBox MB_OKCANCEL|MB_ICONEXCLAMATION "The installed ${LEGACY_SHORTCUT} is running and has to close first. A recording in progress will stop.$\n$\nClose it and continue?" IDCANCEL`
        Quit
      ${EndIf}
    ${EndIf}
  ${EndIf}
  ${If} $0 == 0
    DetailPrint "Closing the installed ${LEGACY_SHORTCUT}..."
    !insertmacro EndRunningExe "${LEGACY_EXE}" ""
    StrCpy $1 0
    ${Do}
      Sleep 500
      !insertmacro FindRunningExe "${LEGACY_EXE}"
      ${If} $0 != 0
        ${ExitDo}
      ${EndIf}
      IntOp $1 $1 + 1
    ${LoopUntil} $1 >= ${LEGACY_CLOSE_WAIT}
    ${If} $0 == 0
      DetailPrint "It didn't close in time, so it is being ended."
      !insertmacro EndRunningExe "${LEGACY_EXE}" "/F"
      Sleep 500
    ${EndIf}
  ${EndIf}
!macroend

; Removes the 0.1.x install in $LegacyDir with its own uninstaller, and sets $LegacyUninstallCode and
; $LegacyHadDesktopLink. A file still in use makes the uninstaller put everything back and exit with
; 2, so it is tried five times a second apart, as electron-builder's installers try it.
;
; An install whose uninstaller is gone can't be removed that way. Then only what would bring 0.1.x
; back is taken away: its exe, its two shortcuts and its key. The rest of its files stay where they
; are. Uses $R4 and $R5.
!macro UninstallLegacyApp
  StrCpy $LegacyUninstallCode 0
  StrCpy $LegacyHadDesktopLink 0
  ${If} $LegacyDir != ""
    ReadRegStr $R5 HKCU "${LEGACY_INSTALL_KEY}" "ShortcutName"
    ${If} $R5 == ""
      StrCpy $R5 "${LEGACY_SHORTCUT}"
    ${EndIf}
    ${If} ${FileExists} "${LEGACY_DESKTOP_DIR}\$R5.lnk"
      StrCpy $LegacyHadDesktopLink 1
    ${EndIf}
    ${If} ${FileExists} "$LegacyDir\${LEGACY_UNINSTALLER}"
      DetailPrint "Removing the installed ${LEGACY_SHORTCUT}..."
      InitPluginsDir
      CopyFiles /SILENT /FILESONLY "$LegacyDir\${LEGACY_UNINSTALLER}" "$PLUGINSDIR\previous-version.exe"
      StrCpy $R4 0
      ${Do}
        IntOp $R4 $R4 + 1
        ClearErrors
        ; _?= has to come last and unquoted, spaces in the folder or not.
        ExecWait '"$PLUGINSDIR\previous-version.exe" /S /KEEP_APP_DATA /currentuser --updated _?=$LegacyDir' $LegacyUninstallCode
        ${If} ${Errors}
          ; It could not be started at all.
          StrCpy $LegacyUninstallCode -1
        ${EndIf}
        ${If} $LegacyUninstallCode == 0
          ${ExitDo}
        ${EndIf}
        Sleep 1000
      ${LoopUntil} $R4 >= 5
      Delete "$PLUGINSDIR\previous-version.exe"
    ${Else}
      DetailPrint "The installed ${LEGACY_SHORTCUT} has lost its uninstaller. Removing its exe and shortcuts."
      Delete "$LegacyDir\${LEGACY_EXE}"
      Delete "${LEGACY_DESKTOP_DIR}\$R5.lnk"
      Delete "${LEGACY_STARTMENU_DIR}\$R5.lnk"
      DeleteRegKey HKCU "${LEGACY_INSTALL_KEY}"
    ${EndIf}
    ClearErrors
  ${EndIf}
!macroend

; Removes 0.1.x's sign-in entry, under both names it has had. 0.1.x's uninstaller leaves it, and it
; starts an exe that is gone. This app's own entry has another name (the product name) and is written
; by the app, from the preference it took over from 0.1.x.
!macro RemoveLegacySignIn
  DeleteRegValue HKCU "${RUN_KEY}" "${LEGACY_RUN_VALUE}"
  DeleteRegValue HKCU "${RUN_KEY}" "${LEGACY_RUN_VALUE_OLD}"
  DeleteRegValue HKCU "${RUN_APPROVED_KEY}" "${LEGACY_RUN_VALUE}"
  DeleteRegValue HKCU "${RUN_APPROVED_KEY}" "${LEGACY_RUN_VALUE_OLD}"
  ClearErrors
!macroend

; The whole takeover, in the order it has to happen. Afterwards $LegacyUninstallCode says whether to
; go on: 0, and the folder is free for this app; anything else, and 0.1.x is still installed whole,
; sign-in entry included, so the caller stops without having changed anything.
!macro TakeOverLegacyInstall
  !insertmacro FindLegacyInstall
  ${If} $LegacyDir != ""
    !insertmacro StopLegacyApp
  ${EndIf}
  !insertmacro UninstallLegacyApp
  ${If} $LegacyUninstallCode == 0
    !insertmacro RemoveLegacySignIn
  ${EndIf}
!macroend
