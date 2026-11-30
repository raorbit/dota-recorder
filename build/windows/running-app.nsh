; How the installer finds the app as this user runs it, and ends it.
;
; Each Windows account has its own install, so an installer must never wait for another account's
; copy, let alone end it: tasklist and taskkill are given the app's image name and this account's.
;
; Both run straight from $SYSDIR, with no cmd in between. They run elevated when the user starts the
; installer with "Run as administrator" (and so do the finish page's launch of the app and later
; self-updates), and a cmd would first run the AutoRun commands anything the user runs can set, then
; put %USERNAME%, which anything the user runs can set too, into its line before reading it. So the
; account's name comes from Windows (UserInfo::GetName) rather than the environment, and tasklist's
; output is read here rather than piped through find.
;
; The same two macros find and end the installed 0.1.x when this installer takes it over
; (legacy-install.nsh), by its image name, which has spaces in it.
;
; This lives apart from installer.nsi so that installer_windows_test.go can compile it into a probe
; and run it against a real process. Include LogicLib.nsh and define PRODUCT_EXE first.

Var AppUser

; Sets $0 to 0 while a process of this account runs under the image name IMAGE, and to 1 when none
; does. tasklist exits 0 either way, but in CSV each process it lists starts with its image name in
; quotes, and when none matches it prints a line of text instead. Uses $2 and $3.
!macro FindRunningExe IMAGE
  UserInfo::GetName
  Pop $AppUser
  nsExec::ExecToStack '"$SYSDIR\tasklist.exe" /FI "IMAGENAME eq ${IMAGE}" /FI "USERNAME eq $AppUser" /FO CSV /NH'
  Pop $0
  Pop $2
  StrLen $3 '"${IMAGE}"'
  StrCpy $2 $2 $3
  ${If} $0 == 0
  ${AndIf} $2 == '"${IMAGE}"'
    StrCpy $0 0
  ${Else}
    StrCpy $0 1
  ${EndIf}
!macroend

; Ends this account's processes under the image name IMAGE. Without /F, taskkill asks their windows
; to close. /F ends them outright. Sets $0 to taskkill's exit code.
!macro EndRunningExe IMAGE FORCE
  UserInfo::GetName
  Pop $AppUser
  nsExec::Exec '"$SYSDIR\taskkill.exe" ${FORCE} /FI "IMAGENAME eq ${IMAGE}" /FI "USERNAME eq $AppUser"'
  Pop $0
!macroend

; Sets $0 to 0 while the app runs, and to 1 when it doesn't. Uses $2 and $3.
!macro FindRunningApp
  !insertmacro FindRunningExe "${PRODUCT_EXE}"
!macroend

; Asked without /F, Wails quits when its hidden window is closed, the way the tray's Quit does, so a
; recording is finished and the database closed. Sets $0 to taskkill's exit code.
!macro EndRunningApp FORCE
  !insertmacro EndRunningExe "${PRODUCT_EXE}" "${FORCE}"
!macroend
