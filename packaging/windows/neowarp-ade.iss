; See docs/adr/0007-runtime-isolation-and-coexistence-boundaries.md.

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
CloseApplications=no
RestartApplications=no
SetupMutex={#AppMutexName}Setup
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
Source: "{#StageDir}\{#MyAppExeName}"; DestDir: "{app}"; \
  Flags: ignoreversion restartreplace
Source: "{#StageDir}\current.json"; DestDir: "{app}"; \
  Flags: onlyifdoesntexist
Source: "{#StageDir}\icon.ico"; DestDir: "{app}"; Flags: ignoreversion

Source: "{#VerStage}\neowarp.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\neowarp-pty.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\neowarpd.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\neowarp-edge.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\neowarp-agent.exe"; DestDir: "{#VerDest}"; Flags: ignoreversion

Source: "{#VerStage}\ghostty-vt.dll"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion
Source: "{#VerStage}\conpty.dll"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\{#Arch}\OpenConsole.exe"; DestDir: "{#VerDest}\{#Arch}"; \
  Flags: ignoreversion

Source: "{#VerStage}\SHA256SUMS.txt"; DestDir: "{#VerDest}"; Flags: ignoreversion

Source: "{#VerStage}\assets\bootstrap\*"; \
  DestDir: "{#VerDest}\assets\bootstrap"; \
  Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#VerStage}\assets\skills\*"; \
  DestDir: "{#VerDest}\assets\skills"; \
  Flags: ignoreversion recursesubdirs createallsubdirs

Source: "{#VerStage}\LICENSE-AGPL"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\LICENSE-MIT"; DestDir: "{#VerDest}"; Flags: ignoreversion
Source: "{#VerStage}\LICENSE-WINDOWS-TERMINAL"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion
Source: "{#VerStage}\THIRD_PARTY_LICENSES.md"; DestDir: "{#VerDest}"; \
  Flags: ignoreversion

[Registry]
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

Root: HKA; \
  Subkey: "Software\Microsoft\Windows\CurrentVersion\App Paths\neowarp-ade.exe"; \
  ValueType: string; ValueName: ""; ValueData: "{app}\{#MyAppExeName}"; \
  Flags: uninsdeletekey
Root: HKA; \
  Subkey: "Software\Microsoft\Windows\CurrentVersion\App Paths\neowarp-ade.exe"; \
  ValueType: string; ValueName: "Path"; ValueData: "{app}"; \
  Flags: uninsdeletevalue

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
Filename: "{app}\{#MyAppExeName}"; \
  Parameters: "--drain-handoff --target-version={#MyAppVersion}"; \
  Flags: runhidden waituntilterminated; \
  StatusMsg: "Preparing NeoWarp ADE upgrade handoff..."
Filename: "{app}\{#MyAppExeName}"; \
  Parameters: "--shim-switch-version={#MyAppVersion} -pty-protocol-version 1 -agent-protocol-version 1 --gc"; \
  Flags: runhidden waituntilterminated; \
  StatusMsg: "Activating NeoWarp ADE {#MyAppVersion}..."
Filename: "{app}\{#MyAppExeName}"; Parameters: "--shim-detach"; \
  Description: "{cm:LaunchProgram,{#StringChange(MyAppName, '&', '&&')}}"; \
  Flags: postinstall runhidden nowait skipifsilent
