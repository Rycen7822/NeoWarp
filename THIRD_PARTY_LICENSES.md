# Third-Party Licenses and Notices

NeoWarp ADE retains the repository's [GNU AGPL v3](LICENSE-AGPL) license and
[MIT](LICENSE-MIT) license attribution, together with the third-party components
and runtime boundaries documented below.

## Independent-Process JSON-RPC Plugin Boundary Notice

Optional TypeScript plugins (`packages/plugin-sdk/`, `plugins/*`) and external
agent or MCP servers execute in independent OS processes (such as on-demand
Node.js hosts or external CLIs) and communicate with NeoWarp binaries solely
through versioned JSON-RPC messages over stdio, Windows Named Pipes, or Unix
domain sockets. They are not statically or dynamically linked into NeoWarp Go
binaries.

## Core Third-Party Components

### MyGo (`github.com/egoist/mygo`)

- **License**: MIT License (full text in `third_party/mygo/LICENSE`)
- **Copyright**: Copyright (c) 2026 MyGo contributors
- **Pinned Baseline**: `v1.0.0-beta.11` (`391364077e27fa38b3fc1030569aca603e18cd5c`)
- **Upstream**: https://github.com/egoist/mygo

### Ghostty (`libghostty-vt`)

- **License**: MIT License
- **Copyright**: Copyright (c) Ghostty contributors
- **Pinned Source**: `https://github.com/ghostty-org/ghostty/tree/befcdfd2c3a1cb24d9ec886e93c95b2b5daa7028` (`1.3.2-dev`)
- **Manifest**: `third_party/mygo/plugins/terminal/mygo-plugin.json`

### Microsoft Windows Terminal ConPTY (`conpty.dll`, `OpenConsole.exe`)

- **License**: MIT License (full text in `assets/windows/LICENSE-WINDOWS-TERMINAL`)
- **Copyright**: Copyright (c) Microsoft Corporation. All rights reserved.
- **Bundled Paths**: `assets/windows/x64/` and `assets/windows/arm64/`

### Hack Typeface (`Hack-*.ttf`)

- **License**: MIT License & Bitstream Vera License (full text in `assets/fonts/hack/LICENSE.md`)
- **Copyright**: Copyright (c) 2018 Source Foundry Authors; Bitstream Vera Sans Mono Copyright (c) 2003 Bitstream Inc.
- **Bundled Path**: `assets/fonts/hack/`

### `modernc.org/sqlite` and `modernc.org/libc`

- **License**: BSD-3-Clause License (`modernc.org/sqlite v1.63.0`, `modernc.org/libc v1.80.1`)
- **Copyright**: Copyright (c) 2017 The Sqlite Authors. All rights reserved.
- **Underlying SQLite Engine**: Public Domain (https://www.sqlite.org/copyright.html)

### TypeScript Build Tooling (Development Dependencies)

- **TypeScript (`7.0.2`)**: Apache-2.0 License (Copyright (c) Microsoft Corporation)
- **esbuild (`0.28.2`)**: MIT License (Copyright (c) Evan Wallace)
- **`@types/node`**: MIT License (DefinitelyTyped contributors)

### Upstream Warp Attribution

- **Heritage**: NeoWarp originally forked from Warp (Copyright (C) 2020-2026 Denver
  Technologies, Inc.). Applicable upstream AGPL v3 ([LICENSE-AGPL](LICENSE-AGPL))
  and MIT ([LICENSE-MIT](LICENSE-MIT)) notices are preserved in this repository.
