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
; An install for everyone. 0.1.x's installer also offered "anyone who uses this computer", which
; puts the files under Program Files, the keys under HKLM (in the 64-bit view) and the shortcuts
; where every account sees them. This installer runs without administrator rights, as 0.1.x's
; updater starts it, and this app is always installed for one user. So such an install is removed
; through one request for administrator rights, and this app then goes into the user's own folder.
;
; What runs with those rights is one cmd from the system folder, with a command line made of nothing
; but constants: it ends 0.1.x in every session, removes its folder, deletes its two keys under HKLM
; and its two shared shortcuts. 0.1.x's own uninstaller is NOT what runs. Started in place it copies
; itself into the user's temporary folder and runs the copy, and it starts PowerShell without
; -NoProfile, which loads a script from the user's Documents: both are places anything the user runs
; can write to, so whatever was there when the prompt was answered would run as administrator.
;   - The folder is renamed first, which fails while anything in it is open, and only a rename that
;     worked is followed by the rest. So a 0.1.x another account is still running stays whole.
;   - The command names the folder and the shortcuts from the Windows folder ($WINDIR\..\Program
;     Files, and so on), not from $PROGRAMFILES64 or the shell's folders: a cmd line may hold no
;     variable whose value anything the user runs can set (scriptcheck_windows_test.go). On a machine
;     that keeps those folders somewhere else the command finds nothing and changes nothing.
;   - Only an install in the folder 0.1.x's installer chose for it, "Dota 2 Recorder" under Program
;     Files, is removed this way. One the user put somewhere else is left installed.
;   - A request that is turned down, or that an account without administrator rights can't answer,
;     leaves that 0.1.x installed too.
; An install that is left does not stop this one: this app is installed for the user beside it, and
; 0.1.x's sign-in entry goes, so this app is the one that starts and records. Stopping instead would
; start 0.1.x again, whose updater would run this installer again a quarter of an hour later, prompt
; and all, for as long as nobody says yes. The other accounts on the computer lose the app with a
; removal. Their recordings, libraries and settings are theirs and stay, and each can install this
; app for themselves.
;
; With administrator rights. An installer someone started with "Run as administrator" would run the
; uninstaller a value under HKCU names with those rights, and anything the user runs can set that
; value. So with the pages showing, an elevated installer leaves a 0.1.x installed for the user alone
; and stops. A silent run is 0.1.x's updater: its rights are the ones 0.1.x itself was running with,
; from that same folder, so nothing is gained there.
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
;   RUN_VALUE             the name of this app's own sign-in entry
;   NOTIFY_SETTINGS_KEY   where Windows keeps each app's notification settings, in HKCU
;   LEGACY_APP_ID         the id Windows knew 0.1.x's notifications by
;   APP_ID                the id it knows this app's by
; and, for an install made for everyone:
;   LEGACY_MACHINE_ROOT           the registry root its keys are under: HKLM
;   LEGACY_MACHINE_INSTALL_KEY    the key under it that holds InstallLocation
;   LEGACY_MACHINE_UNINSTALL_KEY  its uninstall key under the same root
;   LEGACY_MACHINE_DIR            the one folder such an install is removed from
;   LEGACY_MACHINE_PARENT_IN_CMD  the folder that one is in, as the elevated cmd names it
;   LEGACY_MACHINE_LEAF           the install folder's own name
;   LEGACY_MACHINE_DIR_IN_CMD     the two together
;   LEGACY_MACHINE_DESKTOP_DIR    where its Desktop shortcut is, read with every account's folders
;                                 in effect
;   LEGACY_MACHINE_DESKTOP_LINK_IN_CMD and LEGACY_MACHINE_STARTMENU_LINK_IN_CMD
;                                 its two shortcuts as the elevated cmd names them
;   LEGACY_ELEVATE_VERB           the verb that cmd is started with: runas
; A probe may also define LEGACY_ASSUME_ELEVATED (0 or 1) to say whether the installer was given
; administrator rights through a prompt, which a test can't arrange.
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
!insertmacro RequireLegacyDefine RUN_VALUE
!insertmacro RequireLegacyDefine NOTIFY_SETTINGS_KEY
!insertmacro RequireLegacyDefine LEGACY_APP_ID
!insertmacro RequireLegacyDefine APP_ID
!insertmacro RequireLegacyDefine LEGACY_MACHINE_ROOT
!insertmacro RequireLegacyDefine LEGACY_MACHINE_INSTALL_KEY
!insertmacro RequireLegacyDefine LEGACY_MACHINE_UNINSTALL_KEY
!insertmacro RequireLegacyDefine LEGACY_MACHINE_DIR
!insertmacro RequireLegacyDefine LEGACY_MACHINE_PARENT_IN_CMD
!insertmacro RequireLegacyDefine LEGACY_MACHINE_DIR_IN_CMD
!insertmacro RequireLegacyDefine LEGACY_MACHINE_LEAF
!insertmacro RequireLegacyDefine LEGACY_MACHINE_DESKTOP_DIR
!insertmacro RequireLegacyDefine LEGACY_MACHINE_DESKTOP_LINK_IN_CMD
!insertmacro RequireLegacyDefine LEGACY_MACHINE_STARTMENU_LINK_IN_CMD
!insertmacro RequireLegacyDefine LEGACY_ELEVATE_VERB

; How long 0.1.x gets to quit by itself, and then to close when asked, in half seconds.
!define /ifndef LEGACY_QUIT_WAIT 20
!define /ifndef LEGACY_CLOSE_WAIT 30

; The folder 0.1.x is installed in for this user, or blank.
Var LegacyDir
; The folder a 0.1.x made for everyone is installed in, when that is the one folder such an install
; is removed from. Blank otherwise.
Var LegacyMachineDir
; 1 when a 0.1.x made for everyone is installed somewhere this installer doesn't remove it from: in a
; folder someone chose, or under a key whose folder is gone.
Var LegacyMachineElsewhere
; 1 when a 0.1.x made for everyone is still installed after the takeover: it was elsewhere, the
; request for administrator rights was turned down, or one of its files was in use.
Var LegacyMachineLeft
; 1 when this installer has administrator rights it was given through a prompt.
Var LegacyElevated
; 1 when 0.1.x had a shortcut on the Desktop, which its removal takes away.
Var LegacyHadDesktopLink
; 0 when the 0.1.x installed for this user is gone or was never there. Anything else: it is still
; installed and nothing of it has changed. Its uninstaller's exit code when that could not remove it,
; -1 when the uninstaller could not be started, and -4 when it was not started because this
; installer runs with administrator rights.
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

; Sets $LegacyMachineDir and $LegacyMachineElsewhere. electron-builder writes its keys in the 64-bit
; view of the registry, and this installer reads the 32-bit one everywhere else.
;
; The install is one this installer removes only when its key names LEGACY_MACHINE_DIR and the folder
; the elevated cmd would remove is that same folder, which also takes the folder being there: a key
; left behind by a folder someone deleted is an install that is elsewhere. Uses $R6.
!macro FindLegacyMachineInstall
  SetRegView 64
  ReadRegStr $LegacyMachineDir ${LEGACY_MACHINE_ROOT} "${LEGACY_MACHINE_INSTALL_KEY}" "InstallLocation"
  SetRegView 32
  StrCpy $LegacyMachineElsewhere 0
  StrCpy $R6 $LegacyMachineDir 1 -1
  ${If} $R6 == "\"
    StrCpy $LegacyMachineDir $LegacyMachineDir -1
  ${EndIf}
  ${If} $LegacyMachineDir != ""
    ; Blank when the folder isn't there.
    GetFullPathName $R6 "${LEGACY_MACHINE_DIR_IN_CMD}"
    ; != ignores letter case.
    ${If} $LegacyMachineDir != "${LEGACY_MACHINE_DIR}"
    ${OrIf} $R6 != "${LEGACY_MACHINE_DIR}"
      StrCpy $LegacyMachineDir ""
      StrCpy $LegacyMachineElsewhere 1
    ${EndIf}
  ${EndIf}
  ClearErrors
!macroend

; Sets $LegacyElevated: whether this process has administrator rights it was given through a prompt,
; which is token elevation type 2 (full). Type 1 is an account with no split token, where everything
; the user runs has those rights already, and type 3 is the limited half of a split one. Uses $0 to $3.
!macro FindElevation
  StrCpy $LegacyElevated 0
  !ifdef LEGACY_ASSUME_ELEVATED
    StrCpy $LegacyElevated ${LEGACY_ASSUME_ELEVATED}
  !else
    System::Call 'kernel32::GetCurrentProcess()p.r0'
    System::Call 'advapi32::OpenProcessToken(pr0, i 0x0008, *p.r1)i.r2'
    ${If} $2 != 0
      ; TokenElevationType is class 18, a DWORD.
      System::Call 'advapi32::GetTokenInformation(pr1, i 18, *i.r3, i 4, *i.r2)i.r0'
      System::Call 'kernel32::CloseHandle(pr1)'
      ${If} $0 != 0
      ${AndIf} $3 == 2
        StrCpy $LegacyElevated 1
      ${EndIf}
    ${EndIf}
  !endif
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

; Removes the 0.1.x made for everyone in $LegacyMachineDir through one request for administrator
; rights, and sets $LegacyMachineLeft when such an install is still there afterwards, which stops
; nothing (the top of this file says why, and why 0.1.x's own uninstaller isn't used).
;
; The cmd ends 0.1.x in every session and gives it two seconds to go. Then it goes to the folder the
; install's folder is in, and only if it got there clears away what an earlier try may have left
; under the new name and renames the install's folder. Only if that worked (&&) does it remove the
; folder under its new name, delete the two keys in the registry's 64-bit view and the two shortcuts.
; ExecShellWait returns when the cmd is done, so there is nothing to wait for but that.
;
; The line is kept short by naming the folder once: NSIS holds a string of at most 1024 characters
; and cuts a longer one off without a word, which here would be a command that does nothing, or half
; of one (legacy_windows_test.go measures it). Uses $R4 to $R6.
!macro UninstallLegacyMachineApp
  StrCpy $LegacyMachineLeft $LegacyMachineElsewhere
  ${If} $LegacyMachineDir != ""
    ; Its shortcuts are where every account sees them.
    SetShellVarContext all
    StrCpy $R5 "${LEGACY_MACHINE_DESKTOP_DIR}"
    SetShellVarContext current
    StrCpy $R4 0
    ${If} ${FileExists} "$R5\${LEGACY_SHORTCUT}.lnk"
      StrCpy $R4 1
    ${EndIf}
    DetailPrint "Removing the ${LEGACY_SHORTCUT} installed for everyone (asks for administrator rights)..."
    ClearErrors
    ExecShellWait "${LEGACY_ELEVATE_VERB}" "$SYSDIR\cmd.exe" '/d /c ""$SYSDIR\taskkill.exe" /f /im "${LEGACY_EXE}" & "$SYSDIR\ping.exe" -n 3 127.0.0.1 >nul & cd /d "${LEGACY_MACHINE_PARENT_IN_CMD}" && (rd /s /q "${LEGACY_MACHINE_LEAF}.removing" & ren "${LEGACY_MACHINE_LEAF}" "${LEGACY_MACHINE_LEAF}.removing" && (rd /s /q "${LEGACY_MACHINE_LEAF}.removing" & "$SYSDIR\reg.exe" delete "${LEGACY_MACHINE_ROOT}\${LEGACY_MACHINE_INSTALL_KEY}" /f /reg:64 & "$SYSDIR\reg.exe" delete "${LEGACY_MACHINE_ROOT}\${LEGACY_MACHINE_UNINSTALL_KEY}" /f /reg:64 & del /f /q "${LEGACY_MACHINE_DESKTOP_LINK_IN_CMD}" "${LEGACY_MACHINE_STARTMENU_LINK_IN_CMD}"))"' SW_HIDE
    ClearErrors
    !insertmacro FindLegacyMachineInstall
    ${If} $LegacyMachineDir != ""
    ${OrIf} $LegacyMachineElsewhere == 1
      ; Turned down, not to be had, or a file of it was in use.
      DetailPrint "The ${LEGACY_SHORTCUT} installed for everyone stays installed."
      StrCpy $LegacyMachineLeft 1
    ${ElseIf} $R4 == 1
      StrCpy $LegacyHadDesktopLink 1
    ${EndIf}
  ${EndIf}
!macroend

; Carries Task Manager's switch for the sign-in entry NAME over to this app's entry. Windows keeps the
; switch per entry name under RUN_APPROVED_KEY, as a binary value whose first byte is odd when the
; entry is switched off. One that is off is written under this app's name as it is, date and all. One
; that is on is what an entry without a value is anyway, so nothing is written. Uses $0 to $3.
!macro KeepLegacySignInSwitch NAME
  System::Alloc 64
  Pop $1
  ; RegGetValueW under HKCU, for a binary value only (0x8). $2 is the room going in and the value's
  ; length coming out.
  System::Call 'advapi32::RegGetValueW(p 0x80000001, w "${RUN_APPROVED_KEY}", w "${NAME}", i 0x8, p 0, p r1, *i 64 r2) i .r0'
  ${If} $0 == 0
  ${AndIf} $2 > 0
    System::Call '*$1(&i1 .r3)'
    IntOp $3 $3 & 1
    ${If} $3 == 1
      ; RegSetKeyValueW, as REG_BINARY (3).
      System::Call 'advapi32::RegSetKeyValueW(p 0x80000001, w "${RUN_APPROVED_KEY}", w "${RUN_VALUE}", i 3, p r1, i r2) i .r0'
    ${EndIf}
  ${EndIf}
  System::Free $1
!macroend

; Removes 0.1.x's sign-in entry, under both names it has had. 0.1.x's uninstaller leaves it, and it
; starts an exe that is gone. This app's own entry has another name (the product name) and is written
; by the app, from the preference it took over from 0.1.x.
;
; Someone who switched 0.1.x's entry off in Task Manager, not in the app, still has that preference
; on, and Windows would start the app's new entry at the next sign-in. So the switch goes over to the
; new name first. The entry 0.1.x has now decides. The older name's switch counts only for a 0.1.x
; from before 0.1.20, which has no entry under the newer name: 0.1.20 and 0.1.21 kept both entries,
; and one of those switched off still left the other starting the app. Uses $0 to $3.
!macro RemoveLegacySignIn
  ReadRegStr $0 HKCU "${RUN_KEY}" "${LEGACY_RUN_VALUE}"
  ${If} $0 != ""
    !insertmacro KeepLegacySignInSwitch "${LEGACY_RUN_VALUE}"
  ${Else}
    !insertmacro KeepLegacySignInSwitch "${LEGACY_RUN_VALUE_OLD}"
  ${EndIf}
  DeleteRegValue HKCU "${RUN_KEY}" "${LEGACY_RUN_VALUE}"
  DeleteRegValue HKCU "${RUN_KEY}" "${LEGACY_RUN_VALUE_OLD}"
  DeleteRegValue HKCU "${RUN_APPROVED_KEY}" "${LEGACY_RUN_VALUE}"
  DeleteRegValue HKCU "${RUN_APPROVED_KEY}" "${LEGACY_RUN_VALUE_OLD}"
  ClearErrors
!macroend

; Moves what the user set for 0.1.x's notifications in Windows' settings (off, no banner, no sound)
; to this app. Windows keeps those per app id, and this app's id is another: its product name, where
; 0.1.x's was its appId. Without the move, notifications someone turned off would be back on.
;
; reg.exe copies the key whole, whatever the types of its values, over what this app's key holds.
; Only a copy that worked is followed by removing 0.1.x's key, so the move happens once: a later
; update finds nothing to move and leaves alone what the user has set for this app since. Uses $0.
!macro KeepLegacyNotificationSettings
  ClearErrors
  EnumRegValue $0 HKCU "${NOTIFY_SETTINGS_KEY}\${LEGACY_APP_ID}" 0
  ${IfNot} ${Errors}
    nsExec::Exec '"$SYSDIR\reg.exe" copy "HKCU\${NOTIFY_SETTINGS_KEY}\${LEGACY_APP_ID}" "HKCU\${NOTIFY_SETTINGS_KEY}\${APP_ID}" /s /f'
    Pop $0
    ${If} $0 == 0
      DeleteRegKey HKCU "${NOTIFY_SETTINGS_KEY}\${LEGACY_APP_ID}"
    ${EndIf}
  ${EndIf}
  ClearErrors
!macroend

; The whole takeover, in the order it has to happen. Afterwards $LegacyUninstallCode says whether to
; go on: 0, and the folder is free for this app; anything else, and the 0.1.x installed for this user
; is still there whole, sign-in entry and notification settings included, so the caller stops without
; having changed anything.
; $LegacyMachineLeft says whether one made for everyone stays beside this app.
;
; An elevated installer with its pages showing is turned away before anything is closed, and only
; when there is a 0.1.x for this user whose uninstaller it would run.
!macro TakeOverLegacyInstall
  !insertmacro FindLegacyInstall
  !insertmacro FindLegacyMachineInstall
  StrCpy $LegacyUninstallCode 0
  StrCpy $LegacyHadDesktopLink 0
  StrCpy $LegacyMachineLeft 0
  ${If} $LegacyDir != ""
  ${AndIfNot} ${Silent}
    !insertmacro FindElevation
    ${If} $LegacyElevated == 1
      StrCpy $LegacyUninstallCode -4
    ${EndIf}
  ${EndIf}
  ${If} $LegacyUninstallCode == 0
    ${If} $LegacyDir != ""
    ${OrIf} $LegacyMachineDir != ""
    ${OrIf} $LegacyMachineElsewhere == 1
      !insertmacro StopLegacyApp
    ${EndIf}
    !insertmacro UninstallLegacyApp
    ${If} $LegacyUninstallCode == 0
      !insertmacro UninstallLegacyMachineApp
      !insertmacro RemoveLegacySignIn
      !insertmacro KeepLegacyNotificationSettings
    ${EndIf}
  ${EndIf}
!macroend
