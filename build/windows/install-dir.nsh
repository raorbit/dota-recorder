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
;   - the folder this app's uninstall key names as its InstallLocation, where InstallDirRegKey points
;     an update and the directory page, even once ${PRODUCT_EXE} has gone from it (antivirus took the
;     unsigned exe, or an uninstall was killed after deleting it) while the obs and ffmpeg folders this
;     app put there stay. Otherwise an update into a folder the user chose would stop with exit 2
;     before it starts the app again. Only this installer writes that value, from a $INSTDIR it had
;     accepted, and NSIS keeps $INSTDIR without a trailing \ (it drops one from /D= and from
;     InstallDirRegKey's value alike), so the two compare as they are, ignoring letter case as
;     Windows does;
;   - the default folder, which is named after this app, so whatever is left in it (an uninstall that
;     couldn't remove a locked file, say) is this app's own. It is also 0.1.x's default folder, where
;     most 0.1.x installs are when their updater hands them over to this app, silently, with nobody
;     to choose another folder;
;   - the folder an installed 0.1.x is in, wherever the user put it. It holds "Dota 2 Recorder.exe"
;     and no ${PRODUCT_EXE}, and this app's uninstall key, which 0.1.x's installer wrote too, names no
;     folder for it. 0.1.x's installer records the folder as InstallLocation under a key of its own,
;     LEGACY_INSTALL_KEY, from a folder it made for the app, and its own uninstaller clears that
;     folder whole on every update. The takeover (legacy-install.nsh) runs that uninstaller there
;     before this app's files go in.
; An uninstall.exe doesn't count: other installers name theirs the same (OBS Studio's has one). Nor
; does a "Dota 2 Recorder.exe" in a folder no key names.
;
; This lives apart from installer.nsi so that installer_windows_test.go can compile it into a probe
; and run it against real folders. Include LogicLib.nsh first, and define PRODUCT_EXE,
; DEFAULT_INSTALL_DIR, UNINSTALL_KEY and LEGACY_INSTALL_KEY (both under HKCU) before inserting the
; macro.

Var InstallDirUsable

; Sets $InstallDirUsable to 1 when the installer may install into $INSTDIR, and to 0 when it may not.
; Uses $R5 to $R9.
!macro CheckInstallDir
  ; Without them the check would read a key that isn't there and never accept the registered folder.
  !ifndef UNINSTALL_KEY
    !error "define UNINSTALL_KEY, the HKCU key whose InstallLocation names the folder this app is installed in"
  !endif
  !ifndef LEGACY_INSTALL_KEY
    !error "define LEGACY_INSTALL_KEY, the HKCU key whose InstallLocation names the folder 0.1.x is installed in"
  !endif
  StrCpy $InstallDirUsable 1
  ${If} $INSTDIR != "${DEFAULT_INSTALL_DIR}"
  ${AndIfNot} ${FileExists} "$INSTDIR\${PRODUCT_EXE}"
    ; $R5: 1 when a key names this folder. == ignores letter case.
    StrCpy $R5 0
    ; The same value installer.nsi's InstallDirRegKey reads.
    ReadRegStr $R7 HKCU "${UNINSTALL_KEY}" "InstallLocation"
    ${If} $R7 != ""
    ${AndIf} $INSTDIR == $R7
      StrCpy $R5 1
    ${EndIf}
    ; The value 0.1.x's installer wrote, without the trailing \ it could have and $INSTDIR never has.
    ReadRegStr $R7 HKCU "${LEGACY_INSTALL_KEY}" "InstallLocation"
    StrCpy $R6 $R7 1 -1
    ${If} $R6 == "\"
      StrCpy $R7 $R7 -1
    ${EndIf}
    ${If} $R7 != ""
    ${AndIf} $INSTDIR == $R7
      StrCpy $R5 1
    ${EndIf}
    ${If} $R5 != 1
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
    ${EndIf}
    ClearErrors
  ${EndIf}
!macroend
