; Pintu's Windows installer: for the current user only (no administrator),
; in %LOCALAPPDATA%\Programs\Pintu, which Pintu can then update by itself.
;
;   makensis -DVERSION=0.2.0 -DEXE=<Pintu.exe> -DICON=<Pintu.ico> -DNOTICES=<file> -DOUT=<Pintu-Setup.exe> installer.nsi
;
; /S installs silently (and doesn't start Pintu).

Unicode true
ManifestDPIAware true
SetCompressor /SOLID lzma
SetDateSave off ; the same installer from the same files
RequestExecutionLevel user
Name "Pintu"
OutFile "${OUT}"
InstallDir "$LOCALAPPDATA\Programs\Pintu"
BrandingText " "

!include "MUI2.nsh"
!include "x64.nsh"
!include "WinVer.nsh"

!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\Pintu"

VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "Pintu"
VIAddVersionKey "FileDescription" "Pintu Setup"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Parsa Shamaeezadeh"

!define MUI_ICON "${ICON}"
!define MUI_UNICON "${ICON}"
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE "Pintu is installed"
!define MUI_FINISHPAGE_TEXT "It lives in the system tray, next to the clock."
!define MUI_FINISHPAGE_RUN "$INSTDIR\Pintu.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Open Pintu"
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Function .onInit
  ${IfNot} ${AtLeastWin10}
    MessageBox MB_OK|MB_ICONSTOP "Pintu needs Windows 10 or later." /SD IDOK
    Abort
  ${EndIf}
  ${IfNot} ${RunningX64}
  ${AndIfNot} ${IsNativeARM64}
    MessageBox MB_OK|MB_ICONSTOP "Pintu needs 64-bit Windows." /SD IDOK
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

Function un.onInit
  SetRegView 64
FunctionEnd

; A running Pintu holds its file. It keeps everything in a database that
; survives being stopped at any moment.
!macro StopPintu
  nsExec::Exec 'taskkill /F /T /IM Pintu.exe'
  Pop $0
  Sleep 500
!macroend

; Pintu's window is drawn by WebView2, which Windows 11 has and nearly every
; Windows 10. Where it's missing, get it from Microsoft, and run it only if
; it carries Microsoft's signature.
Function WebView2
  !define WV2 "Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
  ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\${WV2}" "pv"
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    ReadRegStr $0 HKCU "Software\${WV2}" "pv"
  ${EndIf}
  ${If} $0 != ""
  ${AndIf} $0 != "0.0.0.0"
    Return
  ${EndIf}
  DetailPrint "Getting Microsoft's WebView2, which Pintu's window needs…"
  InitPluginsDir
  FileOpen $1 "$PLUGINSDIR\webview2.ps1" w
  FileWrite $1 "$$ErrorActionPreference = 'Stop'; $$ProgressPreference = 'SilentlyContinue'$\r$\n"
  FileWrite $1 "[Net.ServicePointManager]::SecurityProtocol = 'Tls12'$\r$\n"
  FileWrite $1 "$$f = Join-Path $$PSScriptRoot 'webview2.exe'$\r$\n"
  FileWrite $1 "Invoke-WebRequest -UseBasicParsing 'https://go.microsoft.com/fwlink/p/?LinkId=2124703' -OutFile $$f$\r$\n"
  FileWrite $1 "$$s = Get-AuthenticodeSignature $$f$\r$\n"
  FileWrite $1 "if ($$s.Status -ne 'Valid' -or $$s.SignerCertificate.Subject -notmatch 'O=Microsoft Corporation') { exit 2 }$\r$\n"
  FileWrite $1 "exit (Start-Process $$f '/silent /install' -Wait -PassThru).ExitCode$\r$\n"
  FileClose $1
  nsExec::Exec 'powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$PLUGINSDIR\webview2.ps1"'
  Pop $0
  ${If} $0 != 0
    MessageBox MB_OK|MB_ICONEXCLAMATION "WebView2 couldn't be installed, and Pintu's window won't open without it. Install it from microsoft.com/edge/webview2, then open Pintu." /SD IDOK
  ${EndIf}
FunctionEnd

Section
  !insertmacro StopPintu
  SetOutPath "$INSTDIR"
  File "/oname=Pintu.exe" "${EXE}"
  File "/oname=ThirdPartyNotices.txt" "${NOTICES}"
  Call WebView2
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateShortCut "$SMPROGRAMS\Pintu.lnk" "$INSTDIR\Pintu.exe"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayName" "Pintu"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayIcon" "$INSTDIR\Pintu.exe"
  WriteRegStr HKCU "${UNINSTALL}" "Publisher" "Parsa Shamaeezadeh"
  WriteRegStr HKCU "${UNINSTALL}" "URLInfoAbout" "https://pintu.computer"
  WriteRegStr HKCU "${UNINSTALL}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL}" "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "NoRepair" 1
SectionEnd

; Pintu's settings stay (in %APPDATA%\Pintu and the Credential Manager), for
; installing it again. "Pintu.exe reset" erases them.
Section "Uninstall"
  !insertmacro StopPintu
  Delete "$INSTDIR\Pintu.exe"
  Delete "$INSTDIR\Pintu.exe.bak"
  Delete "$INSTDIR\Pintu.exe.old.*"
  Delete "$INSTDIR\ThirdPartyNotices.txt"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\Pintu.lnk"
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "computer.pintu.app"
  DeleteRegKey HKCU "${UNINSTALL}"
SectionEnd
