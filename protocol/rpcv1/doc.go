// Package rpcv1 freezes version 1 of the NeoWarp ADE JSON-RPC 2.0 control
// plane shared between neowarp, neowarpd, and on-demand TypeScript plugin
// hosts (ADE §5.1, §5.2, §9.1, §9.3).
//
// # Transport and Framing
//
// Control-plane messages travel as newline-delimited JSON-RPC 2.0 objects over
// stdio (plugins), Windows Named Pipe (SDDL restricted to current user SID /
// SYSTEM), or Unix domain socket (0700 directory). NeoWarp v1 never starts a
// local HTTP server for control-plane RPC.
//
// For stdio plugin hosts, stdout is strictly reserved for protocol JSON-RPC
// frames; all human/diagnostic logging must be written to stderr. Every frame
// is bounded by MaxControlMessageBytes before parsing.
package rpcv1
