; NSIS installer for Dota 2 Recorder. `task package` builds it with VERSION defined on the makensis
; command line, after building ..\..\bin\dotarec.exe and fetching OBS and ffmpeg.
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
; Where Wails' notifications service registers the app's toasts, keyed by the product name.
!define TOAST_KEY "Software\Classes\AppUserModelId\${PRODUCT_NAME}"
; obs-websocket's port. 0.1.x used the same one, and its installer made a rule of the same name
; for it, so an install that updates into this app keeps the rule it has.
!define OBS_WS_PORT 4466
!define FIREWALL_RULE "${PRODUCT_NAME} OBS WebSocket"
; Where the app registers itself to start at sign-in (internal/shell/loginitem.go).
!define RUN_KEY "Software\Microsoft\Windows\CurrentVersion\Run"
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

Section "Install"
  ; The directory page has checked the folder already. A silent run shows no pages, so this turns
  ; away its /D= before anything is closed or changed, exiting with 2. Without /D= it installs into
  ; the folder the uninstall key names, or the default, both of which the check accepts.
  !insertmacro CheckInstallDir
  ${If} $InstallDirUsable != 1
    MessageBox MB_OK|MB_ICONSTOP "${INSTALL_DIR_TAKEN}" /SD IDOK
    SetErrorLevel 2
    Abort "$INSTDIR already holds other files."
  ${EndIf}

  !insertmacro StopRunningApp

  SetOutPath "$INSTDIR"
  File "..\..\bin\${PRODUCT_EXE}"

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

  !insertmacro ReadUpdateArgs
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
  !insertmacro StopRunningApp

  Delete "$SMPROGRAMS\${PRODUCT_NAME}.lnk"
  Delete "$INSTDIR\${PRODUCT_EXE}"
  Delete "$INSTDIR\uninstall.exe"
  RMDir /r "$INSTDIR\obs"
  RMDir /r "$INSTDIR\ffmpeg"
  RMDir "$INSTDIR"

  ; Otherwise Windows would keep trying to start an exe that is gone at every sign-in.
  DeleteRegValue HKCU "${RUN_KEY}" "${PRODUCT_NAME}"

  !insertmacro RemoveFirewallRule

  ; The toast registration names a COM activator pointing at the exe that was just removed.
  ReadRegStr $0 HKCU "${TOAST_KEY}" "CustomActivator"
  ${If} $0 != ""
    DeleteRegKey HKCU "Software\Classes\CLSID\$0"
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
