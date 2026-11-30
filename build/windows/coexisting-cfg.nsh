; Removes the cfg the coexisting build left in Dota's folder.
;
; Until the cut-over this app ran beside 0.1.x under an identity of its own, and its cfg had a name
; of its own, gamestate_integration_dotarec_go.cfg, pointing Dota at port 3323. The app now uses
; 0.1.x's cfg and port, and nothing listens on 3323, so Dota would go on posting every frame there
; for nothing. Only a machine that ran the coexisting build has the file.
;
; Dota is looked for the way the app looks for it (internal/setup/discovery.go), less carefully:
; under Steam's folder, from the registry, and under every library that Steam's libraryfolders.vdf
; names, always in the folder Steam installs Dota into, "dota 2 beta", without reading Dota's
; manifest for another name. A library path with letters outside the system code page isn't read
; right, since NSIS reads the file as ANSI. In either case the file stays, which costs nothing but
; those posts. Nothing but a file of exactly this name, in exactly this place, is ever deleted.
;
; This lives apart from installer.nsi so that legacy_windows_test.go can compile it into a probe and
; run it against a Steam folder of the test's own. So it doesn't name the registry keys Steam
; records its folder under: installer.nsi does, and a script that defines no STEAM_USER_KEY doesn't
; compile, because a probe that fell back to the real key would delete the cfg of whoever ran the
; tests. Include LogicLib.nsh first, and define:
;   STEAM_USER_KEY     the HKCU key whose SteamPath is Steam's folder, written with forward slashes
;   STEAM_MACHINE_KEY  optional: the HKLM key whose InstallPath is Steam's folder. A probe leaves it
;                      out, since a test can't write a key of its own there.
!ifndef STEAM_USER_KEY
  !error "define STEAM_USER_KEY before including coexisting-cfg.nsh (installer.nsi has the real key; a probe passes one of the test's own)"
!endif
!define COEXISTING_CFG_IN_LIBRARY "steamapps\common\dota 2 beta\game\dota\cfg\gamestate_integration\gamestate_integration_dotarec_go.cfg"

; Takes Steam's folder in $R0, as the registry has it. Uses $R1 to $R8.
Function RemoveCoexistingCfgFromSteam
  ${If} $R0 == ""
    Return
  ${EndIf}
  ; $R1: the folder with back slashes.
  StrCpy $R1 ""
  StrCpy $R2 0
  ${Do}
    StrCpy $R3 $R0 1 $R2
    ${If} $R3 == ""
      ${ExitDo}
    ${EndIf}
    ${If} $R3 == "/"
      StrCpy $R3 "\"
    ${EndIf}
    StrCpy $R1 "$R1$R3"
    IntOp $R2 $R2 + 1
  ${Loop}
  Delete "$R1\${COEXISTING_CFG_IN_LIBRARY}"

  ; Every other library: a line of the vdf that reads  "path"  "D:\\SteamLibrary".
  ClearErrors
  FileOpen $R4 "$R1\steamapps\libraryfolders.vdf" r
  ${If} ${Errors}
    ClearErrors
    Return
  ${EndIf}
  ${Do}
    ClearErrors
    FileRead $R4 $R5
    ${If} ${Errors}
      ${ExitDo}
    ${EndIf}
    ; $R6 walks the line.
    StrCpy $R6 0
    ${Do}
      StrCpy $R7 $R5 1 $R6
      ${If} $R7 == " "
      ${OrIf} $R7 == "$\t"
        IntOp $R6 $R6 + 1
      ${Else}
        ${ExitDo}
      ${EndIf}
    ${Loop}
    StrCpy $R7 $R5 6 $R6
    ${If} $R7 == '"path"'
      IntOp $R6 $R6 + 6
      ${Do}
        StrCpy $R7 $R5 1 $R6
        ${If} $R7 == " "
        ${OrIf} $R7 == "$\t"
          IntOp $R6 $R6 + 1
        ${Else}
          ${ExitDo}
        ${EndIf}
      ${Loop}
      StrCpy $R7 $R5 1 $R6
      ${If} $R7 == '"'
        IntOp $R6 $R6 + 1
        ; $R8: the value up to its closing quote. A \ escapes the character after it.
        StrCpy $R8 ""
        ${Do}
          StrCpy $R7 $R5 1 $R6
          ${If} $R7 == ""
          ${OrIf} $R7 == '"'
            ${ExitDo}
          ${EndIf}
          ${If} $R7 == "\"
            IntOp $R6 $R6 + 1
            StrCpy $R7 $R5 1 $R6
            ${If} $R7 == ""
              ${ExitDo}
            ${EndIf}
          ${EndIf}
          StrCpy $R8 "$R8$R7"
          IntOp $R6 $R6 + 1
        ${Loop}
        ${If} $R8 != ""
          Delete "$R8\${COEXISTING_CFG_IN_LIBRARY}"
        ${EndIf}
      ${EndIf}
    ${EndIf}
  ${Loop}
  FileClose $R4
  ClearErrors
FunctionEnd

; Uses $R0 to $R8.
!macro RemoveCoexistingCfg
  ReadRegStr $R0 HKCU "${STEAM_USER_KEY}" "SteamPath"
  Call RemoveCoexistingCfgFromSteam
  !ifdef STEAM_MACHINE_KEY
    ReadRegStr $R0 HKLM "${STEAM_MACHINE_KEY}" "InstallPath"
    Call RemoveCoexistingCfgFromSteam
  !endif
  ClearErrors
!macroend
