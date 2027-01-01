; NSIS installer for Dota 2 Recorder. `task package` builds it with VERSION defined on the makensis
; command line, after building ..\..\bin\dotarec.exe, writing the license notices beside it
; and fetching OBS and ffmpeg.
;
; The identity here is 0.1.x's own since step 4 of the cut-over (docs/M5-soak-and-cutover.md): its
; display name, its uninstall key, its install folder, its firewall rule. That is what lets the
; updater inside a 0.1.x install run this installer as its next version.

Unicode true
SetCompressor /SOLID lzma

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"
; $StartedAsUpdate and $StartAppAfter, from the command line.
!include "update-args.nsh"

!define PRODUCT_NAME "Dota 2 Recorder"
!define PRODUCT_EXE "dotarec.exe"
!define PUBLISHER "raorbit"
; This product's key in Add/Remove Programs. It is the one 0.1.x's installer wrote: electron-builder
; derives it from the appId dev.dotarec.recorder (a version 5 UUID in its own namespace) and writes
; it without braces.
!define PRODUCT_GUID "b759289b-bdaf-56dc-b0f9-867b779d4d9d"
!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${PRODUCT_GUID}"
; The id Windows knows the app's notifications by. Wails' notifications service uses the product name.
!define APP_ID "${PRODUCT_NAME}"
; Where that service registers the app's toasts.
!define TOAST_KEY "Software\Classes\AppUserModelId\${APP_ID}"
; Where Windows keeps what the user set for each app's notifications, by app id.
!define NOTIFY_SETTINGS_KEY "Software\Microsoft\Windows\CurrentVersion\Notifications\Settings"
; obs-websocket's port. 0.1.x used the same one, and its installer made a rule of the same name
; for it, so an install that updates into this app keeps the rule it has.
!define OBS_WS_PORT 4466
!define FIREWALL_RULE "${PRODUCT_NAME} OBS WebSocket"
; Where the app registers itself to start at sign-in, and under which name
; (internal/shell/loginitem.go).
!define RUN_KEY "Software\Microsoft\Windows\CurrentVersion\Run"
!define RUN_VALUE "${PRODUCT_NAME}"
; Where Windows keeps Task Manager's on/off switch for each sign-in entry.
!define RUN_APPROVED_KEY "Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run"

; The installed 0.1.x this installer takes over (legacy-install.nsh says how, and where each of these
; was read from). electron-builder keeps the install folder and the shortcuts' name under a key of
; its own beside the uninstall key, names the exe after the product and the uninstaller after the exe.
!define LEGACY_INSTALL_KEY "Software\${PRODUCT_GUID}"
!define LEGACY_EXE "Dota 2 Recorder.exe"
!define LEGACY_UNINSTALLER "Uninstall Dota 2 Recorder.exe"
!define LEGACY_SHORTCUT "Dota 2 Recorder"
!define LEGACY_DESKTOP_DIR "$DESKTOP"
!define LEGACY_STARTMENU_DIR "$SMPROGRAMS"
; The names 0.1.x's sign-in entry has had (app/electron/login-item.ts in the 0.1.x repository): its
; appId since 0.1.20, and Electron's default before that.
!define LEGACY_RUN_VALUE "dev.dotarec.recorder"
!define LEGACY_RUN_VALUE_OLD "electron.app.Dota 2 Recorder"
; The id Windows knew 0.1.x's notifications by: its appId, which it set as its AppUserModelID
; (app/electron/main.ts in the 0.1.x repository).
!define LEGACY_APP_ID "dev.dotarec.recorder"
; A 0.1.x installed for everyone who uses the computer: its keys are under HKLM, its files where
; electron-builder puts such an install by default, and its shortcuts on the Desktop and in the Start
; menu every account shares ($DESKTOP is read with those folders in effect). Removing it needs
; administrator rights, and "runas" is the verb that asks for them. The cmd that removes it names the
; folder and the shortcuts from the Windows folder, where Windows puts them unless someone moved
; them, because nothing anyone can set as a user may reach that command line (legacy-install.nsh).
!define LEGACY_MACHINE_ROOT HKLM
!define LEGACY_MACHINE_INSTALL_KEY "Software\${PRODUCT_GUID}"
!define LEGACY_MACHINE_UNINSTALL_KEY "${UNINSTALL_KEY}"
!define LEGACY_MACHINE_LEAF "Dota 2 Recorder"
!define LEGACY_MACHINE_DIR "$PROGRAMFILES64\${LEGACY_MACHINE_LEAF}"
!define LEGACY_MACHINE_PARENT_IN_CMD "$WINDIR\..\Program Files"
!define LEGACY_MACHINE_DIR_IN_CMD "${LEGACY_MACHINE_PARENT_IN_CMD}\${LEGACY_MACHINE_LEAF}"
!define LEGACY_MACHINE_DESKTOP_DIR "$DESKTOP"
!define LEGACY_MACHINE_DESKTOP_LINK_IN_CMD "$WINDIR\..\Users\Public\Desktop\${LEGACY_SHORTCUT}.lnk"
!define LEGACY_MACHINE_STARTMENU_LINK_IN_CMD "$WINDIR\..\ProgramData\Microsoft\Windows\Start Menu\Programs\${LEGACY_SHORTCUT}.lnk"
!define LEGACY_ELEVATE_VERB "runas"
; Where Steam records its folder: SteamPath for the user, and InstallPath for the machine (NSIS reads
; the 32-bit view of HKLM, which is where Steam's installer writes it).
!define STEAM_USER_KEY "Software\Valve\Steam"
!define STEAM_MACHINE_KEY "SOFTWARE\Valve\Steam"
; The WebView2 runtime's entry in Edge Update's client list.
!define WEBVIEW2_CLIENT "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
; Where a first install goes, unless the user picks another folder. It is where 0.1.x's installer
; puts a per-user install by default.
!define DEFAULT_INSTALL_DIR "$LOCALAPPDATA\Programs\Dota 2 Recorder"

; What `task fetch` downloads. They can be pointed elsewhere on the makensis command line; a build
; without them stops here rather than shipping an app that can't record or cut a clip.
!ifndef OBS_SOURCE
  !define OBS_SOURCE "..\obs\obs-portable"
!endif
!ifndef FFMPEG_SOURCE
  !define FFMPEG_SOURCE "..\ffmpeg"
!endif

; FindRunningApp and EndRunningApp: the app as this user runs it.
!include "running-app.nsh"
; CheckInstallDir: whether the chosen folder is one the installer may clear folders in.
!include "install-dir.nsh"
; InstallWhereLegacyIs and TakeOverLegacyInstall: an installed 0.1.x becomes this app.
!include "legacy-install.nsh"
; RemoveCoexistingCfg: the cfg the build that ran beside 0.1.x left in Dota's folder.
!include "coexisting-cfg.nsh"

Name "${PRODUCT_NAME}"
OutFile "..\..\bin\Dota-2-Recorder-Setup-${VERSION}.exe"
RequestExecutionLevel user
InstallDir "${DEFAULT_INSTALL_DIR}"
InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"
ShowInstDetails show
ManifestDPIAware true

VIProductVersion "${VERSION}.0"
VIFileVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "${PRODUCT_NAME}"
VIAddVersionKey "FileDescription" "${PRODUCT_NAME} Setup"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "CompanyName" "${PUBLISHER}"
VIAddVersionKey "LegalCopyright" "Copyright 2026 ${PUBLISHER}"

!define MUI_ICON "..\icon.ico"
!define MUI_UNICON "..\icon.ico"
!define MUI_ABORTWARNING

!define MUI_PAGE_CUSTOMFUNCTION_LEAVE LeaveInstallDirPage
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN "$INSTDIR\${PRODUCT_EXE}"
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

!define INSTALL_DIR_TAKEN "$INSTDIR already holds other files.$\n$\nChoose an empty folder, or the one ${PRODUCT_NAME} is installed in. Installing replaces the obs folder in it, and uninstalling removes the obs and ffmpeg folders."
!define LEGACY_STILL_INSTALLED "The installed ${PRODUCT_NAME} could not be removed, so the install has stopped and nothing was changed. A file of it may be in use.$\n$\nClose anything that has its folder open and run this installer again."
!define LEGACY_NOT_AS_ADMINISTRATOR "This installer was started with administrator rights, and it does not remove the installed ${PRODUCT_NAME} that way. Nothing was changed.$\n$\nStart it again without $\"Run as administrator$\"."
!define LEGACY_MACHINE_LEFT "The ${PRODUCT_NAME} that was installed for everyone on this computer is still installed: it is in a folder of someone's choosing, or it could not be removed without administrator rights.$\n$\nThis version is now installed for you, and it is the one that starts when you sign in. You can remove the older one under Apps in Settings."

; Before any page: an update of an installed 0.1.x goes where 0.1.x is, and the directory page starts
; from that folder.
Function .onInit
  !insertmacro InstallWhereLegacyIs
FunctionEnd

; Keeps the user on the directory page until the folder is one install-dir.nsh allows.
Function LeaveInstallDirPage
  !insertmacro CheckInstallDir
  ${If} $InstallDirUsable != 1
    MessageBox MB_OK|MB_ICONEXCLAMATION "${INSTALL_DIR_TAKEN}"
    Abort
  ${EndIf}
FunctionEnd

; Scopes the managed OBS control port to loopback. obs-websocket binds every interface and has no
; bind-address option; Windows never filters loopback traffic, so an inbound block rule on the port
; shuts out the LAN while the app's own 127.0.0.1 client keeps working.
;
; Firewall edits need admin, so this goes through one elevated cmd (delete any stale rule, then
; add). It is non-fatal: if the user declines the prompt the install still completes, and
; obs-websocket's own password still protects the port.
;
; An update skips this (update-args.nsh says how the installer knows it is one). The rule is keyed
; to the port rather than the install path, so it stays valid across updates, and the "runas" verb
; would raise a UAC prompt even under /S.
;
; Every program the installer starts is named by its full path, here and in running-app.nsh. Windows
; looks for a bare name in the installer's own folder first, and a downloaded installer sits in
; Downloads, where any web page can leave a cmd.exe or a taskkill.exe (scriptcheck_windows_test.go
; holds the line). After /c, cmd drops the first and last quote of the line it is given, which is why
; each such line is wrapped in one more pair.
;
; Every cmd also gets /d, which skips the AutoRun commands cmd otherwise runs from the registry
; before anything else. Anything the user runs can set HKCU's, and without /d the firewall step's cmd
; would run them with the administrator rights the prompt just granted, before either netsh call.
; /d doesn't change how cmd reads the quotes after /c.
!macro AddFirewallRule
  DetailPrint "Scoping the OBS control port (${OBS_WS_PORT}) to loopback (may prompt for administrator)..."
  ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c ""$SYSDIR\netsh.exe" advfirewall firewall delete rule name="${FIREWALL_RULE}" protocol=TCP localport=${OBS_WS_PORT} & "$SYSDIR\netsh.exe" advfirewall firewall add rule name="${FIREWALL_RULE}" dir=in action=block protocol=TCP localport=${OBS_WS_PORT}"' SW_HIDE
!macroend

!macro RemoveFirewallRule
  DetailPrint "Removing the OBS control port firewall rule..."
  ExecShellWait "runas" "$SYSDIR\cmd.exe" '/d /c ""$SYSDIR\netsh.exe" advfirewall firewall delete rule name="${FIREWALL_RULE}" protocol=TCP localport=${OBS_WS_PORT}"' SW_HIDE
!macroend

; Windows 11 ships the WebView2 runtime. An older Windows 10 may not have it, and without it the
; window never opens, so the installer carries Microsoft's small bootstrapper for that case
; (`wails3 generate webview2bootstrapper` writes it beside this script).
!macro EnsureWebView2
  ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\${WEBVIEW2_CLIENT}" "pv"
  ${If} $0 == ""
    ReadRegStr $0 HKCU "Software\Microsoft\EdgeUpdate\Clients\${WEBVIEW2_CLIENT}" "pv"
  ${EndIf}
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    DetailPrint "Installing the WebView2 runtime..."
    InitPluginsDir
    SetOutPath "$PLUGINSDIR"
    File "MicrosoftEdgeWebview2Setup.exe"
    ExecWait '"$PLUGINSDIR\MicrosoftEdgeWebview2Setup.exe" /silent /install'
  ${EndIf}
!macroend

; The exe can't be replaced or removed while it runs. Closing it ends a recording in progress, so with
; the pages showing the user is asked first, as 0.1.x asked, and Cancel leaves everything as it was. A
; silent run doesn't ask: it is an update the app started and has already quit for, or a script that
; wants no questions. The app is asked to quit and given about 20 seconds before it is forced. The
; kill takes the app alone, not its process tree: during an update this installer is the app's child,
; and OBS and ffmpeg sit in the app's Job Object, which ends them when the app goes.
!macro StopRunningApp
  !insertmacro FindRunningApp
  ${If} $0 == 0
    ${If} ${Cmd} `MessageBox MB_OKCANCEL|MB_ICONEXCLAMATION "${PRODUCT_NAME} is running and has to close first. A recording in progress will stop.$\n$\nClose it and continue?" /SD IDOK IDCANCEL`
      Quit
    ${EndIf}
    DetailPrint "Closing ${PRODUCT_NAME}..."
    !insertmacro EndRunningApp ""
    StrCpy $1 0
    ${Do}
      Sleep 500
      !insertmacro FindRunningApp
      ${If} $0 != 0
        ${ExitDo}
      ${EndIf}
      IntOp $1 $1 + 1
    ${LoopUntil} $1 >= 30
    ${If} $0 == 0
      DetailPrint "${PRODUCT_NAME} didn't close in time, so it is being ended."
      !insertmacro EndRunningApp "/F"
      Sleep 500
    ${EndIf}
  ${EndIf}
!macroend

; When the installer stops without having changed anything, an updater that asked for the app to be
; started afterwards still gets one started: the app that is installed, which has quit for the update.
; That is 0.1.x when its updater started this, and this app when its own did. Nobody is left without
; a recorder, and the updater offers this version again.
!macro StartWhatIsStillInstalled
  ${If} $StartAppAfter == 1
    ${If} ${FileExists} "$INSTDIR\${LEGACY_EXE}"
      Exec '"$INSTDIR\${LEGACY_EXE}"'
    ${ElseIf} ${FileExists} "$INSTDIR\${PRODUCT_EXE}"
      Exec '"$INSTDIR\${PRODUCT_EXE}"'
    ${EndIf}
  ${EndIf}
!macroend

Section "Install"
  !insertmacro ReadUpdateArgs

  ; The directory page has checked the folder already. A silent run shows no pages, so this turns
  ; away its /D= before anything is closed or changed, exiting with 2. Without /D= it installs into
  ; the folder the uninstall key names, or the default, both of which the check accepts.
  !insertmacro CheckInstallDir
  ${If} $InstallDirUsable != 1
    MessageBox MB_OK|MB_ICONSTOP "${INSTALL_DIR_TAKEN}" /SD IDOK
    !insertmacro StartWhatIsStillInstalled
    SetErrorLevel 2
    Abort "$INSTDIR already holds other files."
  ${EndIf}

  !insertmacro StopRunningApp

  ; An installed 0.1.x goes first: its own uninstaller clears its folder whole, and that is usually
  ; the folder being installed into. If it can't be removed it is still installed and whole, so the
  ; install stops here, with exit code 3 and nothing changed.
  !insertmacro TakeOverLegacyInstall
  ${If} $LegacyUninstallCode != 0
    ${If} $LegacyUninstallCode == -4
      MessageBox MB_OK|MB_ICONSTOP "${LEGACY_NOT_AS_ADMINISTRATOR}" /SD IDOK
    ${Else}
      MessageBox MB_OK|MB_ICONSTOP "${LEGACY_STILL_INSTALLED}" /SD IDOK
    ${EndIf}
    !insertmacro StartWhatIsStillInstalled
    SetErrorLevel 3
    Abort "The installed ${PRODUCT_NAME} could not be removed (code $LegacyUninstallCode)."
  ${EndIf}
  ; One made for everyone that stays is no reason to stop: this app goes in beside it. With the pages
  ; showing, the user is told which of the two they now have.
  ${If} $LegacyMachineLeft == 1
  ${AndIfNot} ${Silent}
    MessageBox MB_OK|MB_ICONINFORMATION "${LEGACY_MACHINE_LEFT}"
  ${EndIf}
  !insertmacro RemoveCoexistingCfg

  SetOutPath "$INSTDIR"
  File "..\..\bin\${PRODUCT_EXE}"
  ; The app's own license, and those of the code built into it (tools/notices writes them).
  File "..\..\LICENSE"
  File "..\..\bin\THIRD-PARTY-NOTICES.txt"

  ; The read-only OBS. The app copies it to a folder it can write to on first run, and again when
  ; the bundled version changes. Cleared first so an update can't leave an older OBS's files mixed in.
  RMDir /r "$INSTDIR\obs"
  SetOutPath "$INSTDIR\obs"
  File /r "${OBS_SOURCE}\*.*"

  SetOutPath "$INSTDIR\ffmpeg"
  File "${FFMPEG_SOURCE}\ffmpeg.exe"
  File "${FFMPEG_SOURCE}\LICENSE"

  !insertmacro EnsureWebView2

  SetOutPath "$INSTDIR"
  WriteUninstaller "$INSTDIR\uninstall.exe"

  CreateShortcut "$SMPROGRAMS\${PRODUCT_NAME}.lnk" "$INSTDIR\${PRODUCT_EXE}"
  ; 0.1.x's installer put a shortcut on the Desktop, and its removal has just taken it away. Someone
  ; who kept it gets it back, pointing at this app. A first install makes none.
  ${If} $LegacyHadDesktopLink == 1
    CreateShortcut "$DESKTOP\${PRODUCT_NAME}.lnk" "$INSTDIR\${PRODUCT_EXE}"
  ${EndIf}

  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "${PRODUCT_NAME}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "Publisher" "${PUBLISHER}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" "$INSTDIR\${PRODUCT_EXE}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL_KEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "EstimatedSize" $0

  ${If} $StartedAsUpdate != 1
    !insertmacro AddFirewallRule
  ${EndIf}
  ${If} $StartAppAfter == 1
    ; A running app started this to replace itself and has quit. Bring the new version back. Whether
    ; it opens its window or stays in the tray is the app's call (internal/update/relaunch.go).
    Exec '"$INSTDIR\${PRODUCT_EXE}"'
  ${EndIf}
SectionEnd

Section "Uninstall"
  !insertmacro ReadUpdateArgs
  !insertmacro StopRunningApp

  Delete "$SMPROGRAMS\${PRODUCT_NAME}.lnk"
  ; There only where the install took over a 0.1.x that had one.
  Delete "$DESKTOP\${PRODUCT_NAME}.lnk"
  Delete "$INSTDIR\${PRODUCT_EXE}"
  Delete "$INSTDIR\LICENSE"
  Delete "$INSTDIR\THIRD-PARTY-NOTICES.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir /r "$INSTDIR\obs"
  RMDir /r "$INSTDIR\ffmpeg"
  RMDir "$INSTDIR"

  ; Otherwise Windows would keep trying to start an exe that is gone at every sign-in. Task Manager's
  ; switch for the entry goes with it: left behind and off, it would keep a later install from
  ; starting at sign-in with nothing to show why.
  DeleteRegValue HKCU "${RUN_KEY}" "${RUN_VALUE}"
  DeleteRegValue HKCU "${RUN_APPROVED_KEY}" "${RUN_VALUE}"

  ; An installer that replaces this app runs this uninstaller with --updated, as electron-builder's
  ; installers do, 0.1.x's included: someone going back to 0.1.x. The rule is the next version's too
  ; (same name, same port), so it stays, and the prompt for administrator rights with it.
  ${If} $StartedAsUpdate != 1
    !insertmacro RemoveFirewallRule
  ${EndIf}

  ; The toast registration names a COM activator pointing at the exe that was just removed. The app
  ; is a 64-bit program and registered the activator in the registry's 64-bit view. This uninstaller
  ; is a 32-bit one, and under HKCU's classes Windows keeps a CLSID list of its own for those, so
  ; without the switch of view the delete looked in the wrong list and the activator stayed.
  ReadRegStr $0 HKCU "${TOAST_KEY}" "CustomActivator"
  ${If} $0 != ""
    SetRegView 64
    DeleteRegKey HKCU "Software\Classes\CLSID\$0"
    SetRegView 32
  ${EndIf}
  DeleteRegKey HKCU "${TOAST_KEY}"
  ; Wails' notifications service saves its (empty) category list here on every clean quit.
  DeleteRegKey HKCU "Software\${PRODUCT_NAME}"

  ; The WebView2 profile, the app's working copy of OBS and a downloaded update are regenerable.
  ; Everything else under the data dir stays, as it did in 0.1.x: an uninstall must never cost
  ; anyone their library.
  RMDir /r "$APPDATA\dota-recorder\webview2"
  RMDir /r "$APPDATA\dota-recorder\updates"
  RMDir /r "$LOCALAPPDATA\dota-recorder\obs"
  RMDir "$LOCALAPPDATA\dota-recorder"

  DeleteRegKey HKCU "${UNINSTALL_KEY}"
SectionEnd
