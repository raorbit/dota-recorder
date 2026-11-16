; Whether the installer may install into $INSTDIR.
;
; An install clears $INSTDIR\obs before it copies OBS in, so an update can't leave an older OBS's
; files mixed in, and an uninstall removes $INSTDIR\obs and $INSTDIR\ffmpeg whole. That is safe only
; in a folder this app owns. The directory page takes any folder the user types (NSIS adds the product
; folder only to one picked with Browse), and so does /D=, so a typed D:\Tools holding the user's own
; portable OBS or ffmpeg would lose it. So the installer goes on only into:
;   - a folder that doesn't exist yet, or is empty;
;   - one that holds ${PRODUCT_EXE}, an earlier install of this app. An update installs in place: this
;     app's updater (/S /UPDATE) and 0.1.x's (--updated /S --force-run) pass no /D=, so $INSTDIR is the
;     folder this app's uninstall key names, or the default;
;   - the default folder, which is named after this app, so whatever is left in it (an uninstall that
;     couldn't remove a locked file, say) is this app's own. 0.1.x's updater installs there when it
;     hands a 0.1.x install over to this app, silently, with nobody to choose another folder.
; An uninstall.exe doesn't count: other installers name theirs the same (OBS Studio's has one).
;
; This lives apart from installer.nsi so that installer_windows_test.go can compile it into a probe
; and run it against real folders. Include LogicLib.nsh first, and define PRODUCT_EXE and
; DEFAULT_INSTALL_DIR before inserting the macro.

Var InstallDirUsable

; Sets $InstallDirUsable to 1 when the installer may install into $INSTDIR, and to 0 when it may not.
; Uses $R8 and $R9.
!macro CheckInstallDir
  StrCpy $InstallDirUsable 1
  ${If} $INSTDIR != "${DEFAULT_INSTALL_DIR}"
  ${AndIfNot} ${FileExists} "$INSTDIR\${PRODUCT_EXE}"
    ; A folder that doesn't exist has no . and .., so FindFirst finds nothing in it at all.
    ClearErrors
    FindFirst $R8 $R9 "$INSTDIR\*"
    ${DoUntil} ${Errors}
      ${If} $R9 != "."
      ${AndIf} $R9 != ".."
        StrCpy $InstallDirUsable 0
        ${ExitDo}
      ${EndIf}
      FindNext $R8 $R9
    ${Loop}
    FindClose $R8
    ClearErrors
  ${EndIf}
!macroend
