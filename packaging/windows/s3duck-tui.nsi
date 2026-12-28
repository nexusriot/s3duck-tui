; Windows installer for s3duck-tui, built by makensis (NSIS 3) on Linux:
;
;   makensis -DVERSION=X.Y.Z -DEXE=/abs/s3duck-tui.exe -DLICENSE=/abs/LICENSE \
;            -DOUTFILE=/abs/out-setup.exe packaging/windows/s3duck-tui.nsi
;
; Installs into Program Files (64-bit), adds a Start menu shortcut, an
; Add/Remove Programs entry, and (optional component, on by default) the
; install directory to the system PATH so `s3duck-tui` works from any console.

Unicode true
SetCompressor /SOLID lzma
; Leave file times out of the installer: they are the build machine's, and would
; make every build of the same tree a different file.
SetDateSave off

!include "MUI2.nsh"
!include "x64.nsh"
!include "WordFunc.nsh"
!include "StrFunc.nsh"
${StrStr}
!include "WinMessages.nsh"

!define APP       "s3duck-tui"
!define PUBLISHER "Vladislav Ananev"
!define URL       "https://github.com/nexusriot/s3duck-tui"
!define UNINST_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP}"
!define ENV_KEY    "SYSTEM\CurrentControlSet\Control\Session Manager\Environment"

Name "${APP} ${VERSION}"
OutFile "${OUTFILE}"
InstallDir "$PROGRAMFILES64\${APP}"
InstallDirRegKey HKLM "${UNINST_KEY}" "InstallLocation"
RequestExecutionLevel admin
ShowInstDetails show
ShowUninstDetails show

VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName"     "${APP}"
VIAddVersionKey "ProductVersion"  "${VERSION}"
VIAddVersionKey "FileVersion"     "${VERSION}"
VIAddVersionKey "FileDescription" "${APP} installer"
VIAddVersionKey "CompanyName"     "${PUBLISHER}"
VIAddVersionKey "LegalCopyright"  "MIT License"

!define MUI_ABORTWARNING
!insertmacro MUI_PAGE_LICENSE "${LICENSE}"
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "${APP} requires 64-bit Windows."
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

Function un.onInit
  SetRegView 64
FunctionEnd

Section "${APP} (required)" SecMain
  SectionIn RO
  SetOutPath "$INSTDIR"
  File "/oname=${APP}.exe" "${EXE}"
  File "/oname=LICENSE.txt" "${LICENSE}"
  WriteUninstaller "$INSTDIR\uninstall.exe"

  CreateDirectory "$SMPROGRAMS\${APP}"
  CreateShortcut "$SMPROGRAMS\${APP}\${APP}.lnk" "$INSTDIR\${APP}.exe"
  CreateShortcut "$SMPROGRAMS\${APP}\Uninstall ${APP}.lnk" "$INSTDIR\uninstall.exe"

  WriteRegStr   HKLM "${UNINST_KEY}" "DisplayName"     "${APP}"
  WriteRegStr   HKLM "${UNINST_KEY}" "DisplayVersion"  "${VERSION}"
  WriteRegStr   HKLM "${UNINST_KEY}" "Publisher"       "${PUBLISHER}"
  WriteRegStr   HKLM "${UNINST_KEY}" "URLInfoAbout"    "${URL}"
  WriteRegStr   HKLM "${UNINST_KEY}" "DisplayIcon"     "$INSTDIR\${APP}.exe"
  WriteRegStr   HKLM "${UNINST_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr   HKLM "${UNINST_KEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegDWORD HKLM "${UNINST_KEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINST_KEY}" "NoRepair" 1
SectionEnd

; PATH is edited only when it fits NSIS's string buffer with room to spare: a
; PATH read back truncated and written out again would destroy the user's.
Section "Add to system PATH" SecPath
  ReadRegStr $0 HKLM "${ENV_KEY}" "Path"
  StrLen $1 $0
  IntOp $2 ${NSIS_MAX_STRLEN} - 300
  IntCmp $1 $2 0 0 path_too_long
  ${StrStr} $3 ";$0;" ";$INSTDIR;"
  StrCmp $3 "" 0 path_done
  StrCmp $0 "" 0 +3
    StrCpy $0 "$INSTDIR"
    Goto +2
  StrCpy $0 "$0;$INSTDIR"
  WriteRegExpandStr HKLM "${ENV_KEY}" "Path" "$0"
  WriteRegDWORD HKLM "${UNINST_KEY}" "AddedToPath" 1
  SendMessage ${HWND_BROADCAST} ${WM_SETTINGCHANGE} 0 "STR:Environment" /TIMEOUT=5000
  Goto path_done
path_too_long:
  DetailPrint "PATH is too long to edit safely; add $INSTDIR to it by hand."
path_done:
SectionEnd

LangString DESC_SecMain ${LANG_ENGLISH} "The ${APP} program and Start menu shortcut."
LangString DESC_SecPath ${LANG_ENGLISH} "Run ${APP} from any console window."
!insertmacro MUI_FUNCTION_DESCRIPTION_BEGIN
  !insertmacro MUI_DESCRIPTION_TEXT ${SecMain} $(DESC_SecMain)
  !insertmacro MUI_DESCRIPTION_TEXT ${SecPath} $(DESC_SecPath)
!insertmacro MUI_FUNCTION_DESCRIPTION_END

Section "Uninstall"
  ReadRegDWORD $0 HKLM "${UNINST_KEY}" "AddedToPath"
  IntCmp $0 1 0 unpath_done unpath_done
  ReadRegStr $0 HKLM "${ENV_KEY}" "Path"
  StrLen $1 $0
  IntOp $2 ${NSIS_MAX_STRLEN} - 300
  IntCmp $1 $2 0 0 unpath_too_long
  ; Wrap in separators so every entry is ";entry;", drop ours, unwrap.
  ${un.WordReplace} ";$0;" ";$INSTDIR;" ";" "+" $0
  ${un.WordReplace} "$0" ";;" ";" "+" $0
  StrCpy $0 $0 "" 1
  StrCpy $1 $0 1 -1
  StrCmp $1 ";" 0 +2
    StrCpy $0 $0 -1
  WriteRegExpandStr HKLM "${ENV_KEY}" "Path" "$0"
  SendMessage ${HWND_BROADCAST} ${WM_SETTINGCHANGE} 0 "STR:Environment" /TIMEOUT=5000
  Goto unpath_done
unpath_too_long:
  DetailPrint "PATH is too long to edit safely; remove $INSTDIR from it by hand."
unpath_done:

  Delete "$INSTDIR\${APP}.exe"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\${APP}\${APP}.lnk"
  Delete "$SMPROGRAMS\${APP}\Uninstall ${APP}.lnk"
  RMDir "$SMPROGRAMS\${APP}"
  DeleteRegKey HKLM "${UNINST_KEY}"
SectionEnd
