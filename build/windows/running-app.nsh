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
; This lives apart from installer.nsi so that installer_windows_test.go can compile it into a probe
; and run it against a real process. Include LogicLib.nsh and define PRODUCT_EXE first.

Var AppUser

!define OWN_APP '/FI "IMAGENAME eq ${PRODUCT_EXE}" /FI "USERNAME eq $AppUser"'

; Sets $0 to 0 while the app runs, and to 1 when it doesn't. tasklist exits 0 either way, but in CSV
; each process it lists starts with its image name in quotes, and when none matches it prints a line
; of text instead. Uses $2 and $3.
!macro FindRunningApp
  UserInfo::GetName
  Pop $AppUser
  nsExec::ExecToStack '"$SYSDIR\tasklist.exe" ${OWN_APP} /FO CSV /NH'
  Pop $0
  Pop $2
  StrLen $3 '"${PRODUCT_EXE}"'
  StrCpy $2 $2 $3
  ${If} $0 == 0
  ${AndIf} $2 == '"${PRODUCT_EXE}"'
    StrCpy $0 0
  ${Else}
    StrCpy $0 1
  ${EndIf}
!macroend

; Without /F, taskkill asks the app's windows to close. Wails quits when its hidden one is closed, the
; way the tray's Quit does, so a recording is finished and the database closed. /F ends it outright.
; Sets $0 to taskkill's exit code.
!macro EndRunningApp FORCE
  UserInfo::GetName
  Pop $AppUser
  nsExec::Exec '"$SYSDIR\taskkill.exe" ${FORCE} ${OWN_APP}'
  Pop $0
!macroend
