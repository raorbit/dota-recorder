; How the installer was started, read from its command line.
;
; Two updaters start it. This app's own passes `/S /UPDATE` (internal/shell/updates.go). The
; electron-updater inside 0.1.x, which is what runs this installer when a 0.1.x install updates into
; this app, passes `--updated /S --force-run`: `--updated` always, and the other two because 0.1.x
; asks for a silent install that starts the app again (electron-updater 6.8.9, NsisUpdater.doInstall,
; reached from 0.1.x's quitAndInstall(true, true)). NSIS reads /S itself.
;
;   $StartedAsUpdate  1 when a running app started the installer to replace itself. The firewall
;                     step is skipped then: it raises a UAC prompt even under /S, and its rule is
;                     keyed to the port, so the one a first install made still holds.
;   $StartAppAfter    1 when the installer should start the app once the files are in place. Only
;                     in a silent run: with the pages showing, the finish page offers that instead.
;
; `--force-run` starts the app with or without `--updated`, as it does in electron-builder's own
; installers. This lives apart from installer.nsi so that installer_windows_test.go can compile it
; into a probe and run that with each command line. Include LogicLib.nsh and FileFunc.nsh first.

Var StartedAsUpdate
Var StartAppAfter

!macro ReadUpdateArgs
  StrCpy $StartedAsUpdate 0
  StrCpy $StartAppAfter 0
  ${GetParameters} $R0

  ClearErrors
  ${GetOptions} $R0 "/UPDATE" $R1
  ${IfNot} ${Errors}
    StrCpy $StartedAsUpdate 1
    StrCpy $StartAppAfter 1
  ${EndIf}

  ClearErrors
  ${GetOptions} $R0 "--updated" $R1
  ${IfNot} ${Errors}
    StrCpy $StartedAsUpdate 1
  ${EndIf}

  ClearErrors
  ${GetOptions} $R0 "--force-run" $R1
  ${IfNot} ${Errors}
    StrCpy $StartAppAfter 1
  ${EndIf}

  ${IfNot} ${Silent}
    StrCpy $StartAppAfter 0
  ${EndIf}
  ClearErrors
!macroend
