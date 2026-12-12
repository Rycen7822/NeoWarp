; NeoWarp ADE Windows Coexistence Installer (Inno Setup 6.7+)
; Designed for full side-by-side coexistence with legacy Rust NeoWarp v0.2.x
; (ADR-016 / NeoWarp-ADE.md §10.2 & §11.2):
;   - Distinct AppId, InstallDir, AppMutex, AppUserModelID, Registry, DataDir
;   - Versioned payload layout ({app}\versions\<ver>\) + shim ({app}\neowarp.exe)
;   - CloseApplications=no to stage new versions beside running older processes

#define MyAppPublisher "NeoWarp contributors"
#define MyAppURL "https://github.com/Rycen7822/NeoWarp"
#ifndef MyAppName
  #define MyAppName "NeoWarp ADE"
#endif
#ifndef MyAppVersion
  #define MyAppVersion "1.0.0-alpha.1"
#endif
#ifndef MyAppExeName
  #define MyAppExeName "neowarp.exe"
#endif
#ifndef ReleaseChannel
  #define ReleaseChannel "alpha"
#endif
#ifndef Arch
  #define Arch "x64"
#endif
#ifndef StageDir
  #error "StageDir must point to the staged NeoWarp ADE payload directory"
#endif
#ifndef RepoRoot
  #define RepoRoot "..\.."
#endif
#ifndef OutputName
  #define OutputName "NeoWarp-ADE-" + MyAppVersion + "-" + ReleaseChannel + \
    "-windows-" + Arch + "-setup"
#endif

#define ChannelPascalCase \
  (ReleaseChannel == "stable") ? "Stable" : \
  ((ReleaseChannel == "beta") ? "Beta" : \
  ((ReleaseChannel == "alpha") ? "Alpha" : \
  ((ReleaseChannel == "dev") ? "Dev" : \
  ((ReleaseChannel == "oss") ? "Oss" : \
  ((ReleaseChannel == "integration") ? "Integration" : "Custom")))))

#define AppMutexName "Local\NeoWarpADE_" + ChannelPascalCase + "_SingleInstance"
#define ArchAllowed (Arch == "arm64") ? "arm64" : "x64compatible"
#define VersionRelDir "versions\" + MyAppVersion
#define VerStage StageDir + "\" + VersionRelDir
#define VerDest "{app}\" + VersionRelDir
#define MyAppUserModelID "dev.neowarp.NeoWarpADE"

[Setup]
; Distinct AppId from legacy Rust v0.2.x.
AppId=neowarp-ade-{#ReleaseChannel}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppVerName={#MyAppName} {#MyAppVersion}
UninstallDisplayName={#MyAppName}
AppPublisher={#MyAppPublisher}
AppPublisherURL={#MyAppURL}
AppSupportURL={#MyAppURL}
AppUpdatesURL={#MyAppURL}
DefaultDirName={autopf}\NeoWarp ADE
ArchitecturesAllowed={#ArchAllowed}
ArchitecturesInstallIn64BitMode={#ArchAllowed}
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
OutputBaseFilename={#OutputName}
Compression=lzma
SolidCompression=yes
WizardStyle=modern
WizardSmallImageFile="{#RepoRoot}\assets\icons\512x512.png"
SetupIconFile="{#RepoRoot}\assets\icons\icon.ico"
UninstallDisplayIcon="{app}\icon.ico"
; Do not force-close running versions\<old>\ binaries during upgrade.
CloseApplications=no
RestartApplications=no
AppMutex={#AppMutexName}
SetupMutex={#AppMutexName}Setup
; Windows 10 1809 (Build 18362) is required for ConPTY.
MinVersion=10.0.18362
ChangesEnvironment=true
RedirectionGuard=no
#ifdef SIGN_TOOL
SignTool=codesign
SignedUninstaller=yes
#endif

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; \
  GroupDescription: "{cm:AdditionalIcons}"

[Files]
; Stable root entrypoint shim, initial pointer, and icon.
Source: "{#StageDir}\{#MyAppExeName}"; DestDir: "{app}"; \
  Flags: ignoreversion restartreplace
Source: "{#StageDir}\current.json"; DestDir: "{app}"; \
  Flags: onlyifdoesntexist
Source: "{#StageDir}\icon.ico"; DestDir: "{app}"; Flags: ignoreversion

; Versioned NeoWarp ADE executables (all built with -tags mygo_nowebview).
Source: "{#VerStage}\neowarp.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\neowarpd.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\neowarp-runner.exe"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion
Source: "{#VerStage}\neowarp-pty-runner.exe"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion

; Pinned SHA-256 verified libghostty-vt and MIT Windows Terminal ConPTY runtime.
Source: "{#VerStage}\ghostty-vt.dll"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion
Source: "{#VerStage}\conpty.dll"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\{#Arch}\OpenConsole.exe"; DestDir: "{#VerDest}\{#Arch}"; \
  Flags: ignoreversion

; Embedded static Linux WSL runner (CGO_ENABLED=0) and payload checksums.
Source: "{#VerStage}\neowarp-runner-linux-amd64"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion
Source: "{#VerStage}\SHA256SUMS.txt"; DestDir: "{#VerDest}"; Flags: ignoreversion

; Shell integration bootstrap scripts.
Source: "{#VerStage}\assets\bootstrap\*"; \
  DestDir: "{#VerDest}\assets\bootstrap"; \
  Flags: ignoreversion recursesubdirs createallsubdirs

; License and third-party attribution files.
Source: "{#VerStage}\LICENSE-AGPL"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\LICENSE-MIT"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\LICENSE-WINDOWS-TERMINAL"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion
Source: "{#VerStage}\THIRD_PARTY_LICENSES.md"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion

[Registry]
; Isolated NeoWarp ADE registry namespace (never touches legacy Rust v0.2.x).
Root: HKCU; Subkey: "SOFTWARE\NeoWarpADE\{#MyAppName}"; Flags: uninsdeletekey
Root: HKCU; Subkey: "SOFTWARE\NeoWarpADE\{#MyAppName}"; ValueType: string; \
  ValueName: "InstallationPath"; ValueData: "{app}\{#MyAppExeName}"; \
  Flags: uninsdeletevalue
Root: HKCU; Subkey: "SOFTWARE\NeoWarpADE\{#MyAppName}"; ValueType: string; \
  ValueName: "ActiveVersion"; ValueData: "{#MyAppVersion}"; \
  Flags: uninsdeletevalue
Root: HKCU; Subkey: "SOFTWARE\NeoWarpADE\{#MyAppName}"; ValueType: string; \
  ValueName: "ReleaseChannel"; ValueData: "{#ReleaseChannel}"; \
  Flags: uninsdeletevalue

; Distinct App Paths entry so legacy Rust v0.2.x remains untouched.
Root: HKA; \
  Subkey: "Software\Microsoft\Windows\CurrentVersion\App Paths\neowarp-ade.exe"; \
  ValueType: string; ValueName: ""; ValueData: "{app}\{#MyAppExeName}"; \
  Flags: uninsdeletekey
Root: HKA; \
  Subkey: "Software\Microsoft\Windows\CurrentVersion\App Paths\neowarp-ade.exe"; \
  ValueType: string; ValueName: "Path"; ValueData: "{app}"; \
  Flags: uninsdeletevalue

; Isolated Explorer context menus (distinct from legacy Rust v0.2.x).
Root: HKA; Subkey: "Software\Classes\Directory\shell\NeoWarpADETab"; \
  ValueType: string; ValueName: ""; ValueData: "Open {#MyAppName} in new tab"; \
  Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\Directory\shell\NeoWarpADETab"; \
  ValueType: string; ValueName: "Icon"; ValueData: "{app}\icon.ico"
Root: HKA; Subkey: "Software\Classes\Directory\shell\NeoWarpADETab\command"; \
  ValueType: string; ValueName: ""; \
  ValueData: """{app}\{#MyAppExeName}"" ""--shim-detach"" ""neowarp-ade://action/new_tab?path=%1"""

Root: HKA; \
  Subkey: "Software\Classes\Directory\Background\shell\NeoWarpADETab"; \
  ValueType: string; ValueName: ""; ValueData: "Open {#MyAppName} in new tab"; \
  Flags: uninsdeletekey
Root: HKA; \
  Subkey: "Software\Classes\Directory\Background\shell\NeoWarpADETab"; \
  ValueType: string; ValueName: "Icon"; ValueData: "{app}\icon.ico"
Root: HKA; \
  Subkey: "Software\Classes\Directory\Background\shell\NeoWarpADETab\command"; \
  ValueType: string; ValueName: ""; \
  ValueData: """{app}\{#MyAppExeName}"" ""--shim-detach"" ""neowarp-ade://action/new_tab?path=%V"""

Root: HKA; Subkey: "Software\Classes\Directory\shell\NeoWarpADEWindow"; \
  ValueType: string; ValueName: ""; \
  ValueData: "Open {#MyAppName} in new window"; Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\Directory\shell\NeoWarpADEWindow"; \
  ValueType: string; ValueName: "Icon"; ValueData: "{app}\icon.ico"
Root: HKA; \
  Subkey: "Software\Classes\Directory\shell\NeoWarpADEWindow\command"; \
  ValueType: string; ValueName: ""; \
  ValueData: """{app}\{#MyAppExeName}"" ""--shim-detach"" ""neowarp-ade://action/new_window?path=%1"""

Root: HKA; \
  Subkey: "Software\Classes\Directory\Background\shell\NeoWarpADEWindow"; \
  ValueType: string; ValueName: ""; \
  ValueData: "Open {#MyAppName} in new window"; Flags: uninsdeletekey
Root: HKA; \
  Subkey: "Software\Classes\Directory\Background\shell\NeoWarpADEWindow"; \
  ValueType: string; ValueName: "Icon"; ValueData: "{app}\icon.ico"
Root: HKA; \
  Subkey: "Software\Classes\Directory\Background\shell\NeoWarpADEWindow\command"; \
  ValueType: string; ValueName: ""; \
  ValueData: """{app}\{#MyAppExeName}"" ""--shim-detach"" ""neowarp-ade://action/new_window?path=%V"""

[UninstallDelete]
; Clean isolated NeoWarp ADE data dirs only (never legacy Rust v0.2.x).
Type: filesandordirs; Name: "{userappdata}\neowarp-ade"
Type: filesandordirs; Name: "{localappdata}\neowarp-ade"
Type: files; Name: "{app}\current.json"
Type: filesandordirs; Name: "{app}\versions"

[Icons]
Name: "{autoprograms}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; \
  Parameters: "--shim-detach"; IconFilename: "{app}\icon.ico"; \
  AppUserModelID: "{#MyAppUserModelID}"
Name: "{autodesktop}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; \
  Parameters: "--shim-detach"; IconFilename: "{app}\icon.ico"; \
  AppUserModelID: "{#MyAppUserModelID}"; Tasks: desktopicon

[Run]
; Notify any running neowarpd to drain and release SQLite writer lock (§11.2).
Filename: "{app}\{#MyAppExeName}"; \
  Parameters: "--drain-handoff --target-version={#MyAppVersion}"; \
  Flags: runhidden waituntilterminated; \
  StatusMsg: "Preparing NeoWarp ADE upgrade handoff..."
; Atomically switch current.json (preserving rollback) and GC old versions.
Filename: "{app}\{#MyAppExeName}"; \
  Parameters: "--shim-switch-version={#MyAppVersion} --gc"; \
  Flags: runhidden waituntilterminated; \
  StatusMsg: "Activating NeoWarp ADE {#MyAppVersion}..."
Filename: "{app}\{#MyAppExeName}"; Parameters: "--shim-detach"; \
  Description: "{cm:LaunchProgram,{#StringChange(MyAppName, '&', '&&')}}"; \
  Flags: postinstall runhidden nowait skipifsilent
