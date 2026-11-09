; NSIS installer for Dota 2 Recorder (Go). `task package` builds it with VERSION defined on the
; makensis command line, after building ..\..\bin\dotarec.exe.
;
; The identity here is deliberately separate from 0.1.x (its own display name, uninstall key and
; install folder), so this installs beside an installed Dota 2 Recorder without touching it.

Unicode true
SetCompressor /SOLID lzma

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"

!define PRODUCT_NAME "Dota 2 Recorder (Go)"
!define PRODUCT_EXE "dotarec.exe"
!define PUBLISHER "raorbit"
; This product's key in Add/Remove Programs.
!define PRODUCT_GUID "{7C1E2B54-6D0A-4F3B-9E21-3A8F5C7D4B10}"
!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${PRODUCT_GUID}"
; Where Wails' notifications service registers the app's toasts, keyed by the product name.
!define TOAST_KEY "Software\Classes\AppUserModelId\${PRODUCT_NAME}"
; obs-websocket's port for this build. 0.1.x uses 4466 and has its own rule.
!define OBS_WS_PORT 4467
!define FIREWALL_RULE "${PRODUCT_NAME} OBS WebSocket"

Name "${PRODUCT_NAME}"
OutFile "..\..\bin\Dota-2-Recorder-Go-Setup-${VERSION}.exe"
RequestExecutionLevel user
InstallDir "$LOCALAPPDATA\Programs\dota-recorder-go"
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

!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN "$INSTDIR\${PRODUCT_EXE}"
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

; Scopes the managed OBS control port to loopback. obs-websocket binds every interface and has no
; bind-address option; Windows never filters loopback traffic, so an inbound block rule on the port
; shuts out the LAN while the app's own 127.0.0.1 client keeps working.
;
; Firewall edits need admin, so this goes through one elevated cmd (delete any stale rule, then
; add). It is non-fatal: if the user declines the prompt the install still completes, and
; obs-websocket's own password still protects the port.
;
; The app's updater will pass /UPDATE. The rule is keyed to the port rather than the install path,
; so it stays valid across updates, and the "runas" verb would raise a UAC prompt even under /S.
!macro AddFirewallRule
  DetailPrint "Scoping the OBS control port (${OBS_WS_PORT}) to loopback (may prompt for administrator)..."
  ExecShellWait "runas" "cmd.exe" '/c netsh advfirewall firewall delete rule name="${FIREWALL_RULE}" protocol=TCP localport=${OBS_WS_PORT} & netsh advfirewall firewall add rule name="${FIREWALL_RULE}" dir=in action=block protocol=TCP localport=${OBS_WS_PORT}' SW_HIDE
!macroend

!macro RemoveFirewallRule
  DetailPrint "Removing the OBS control port firewall rule..."
  ExecShellWait "runas" "cmd.exe" '/c netsh advfirewall firewall delete rule name="${FIREWALL_RULE}" protocol=TCP localport=${OBS_WS_PORT}' SW_HIDE
!macroend

; The exe can't be replaced or removed while it runs.
!macro StopRunningApp
  nsExec::Exec 'taskkill /F /T /IM ${PRODUCT_EXE}'
  Pop $0
  Sleep 500
!macroend

Section "Install"
  !insertmacro StopRunningApp

  SetOutPath "$INSTDIR"
  File "..\..\bin\${PRODUCT_EXE}"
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

  ${GetParameters} $R0
  ClearErrors
  ${GetOptions} $R0 "/UPDATE" $R1
  ${If} ${Errors}
    !insertmacro AddFirewallRule
  ${EndIf}
SectionEnd

Section "Uninstall"
  !insertmacro StopRunningApp

  Delete "$SMPROGRAMS\${PRODUCT_NAME}.lnk"
  Delete "$INSTDIR\${PRODUCT_EXE}"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"

  !insertmacro RemoveFirewallRule

  ; The toast registration names a COM activator pointing at the exe that was just removed.
  ReadRegStr $0 HKCU "${TOAST_KEY}" "CustomActivator"
  ${If} $0 != ""
    DeleteRegKey HKCU "Software\Classes\CLSID\$0"
  ${EndIf}
  DeleteRegKey HKCU "${TOAST_KEY}"
  ; Wails' notifications service saves its (empty) category list here on every clean quit.
  DeleteRegKey HKCU "Software\${PRODUCT_NAME}"

  ; The WebView2 profile is a regenerable cache. Everything else under the data dir stays, as it
  ; did in 0.1.x: an uninstall must never cost anyone their library.
  RMDir /r "$APPDATA\dota-recorder-go\webview2"

  DeleteRegKey HKCU "${UNINSTALL_KEY}"
SectionEnd
