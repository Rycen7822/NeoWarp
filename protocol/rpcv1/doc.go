// Package rpcv1 freezes version 1 of the NeoWarp ADE JSON-RPC 2.0 control
// plane shared between neowarp and neowarpd.
//
// # Transport and Framing
//
// Control-plane messages travel as newline-delimited JSON-RPC 2.0 objects over
// Windows Named Pipe (SDDL restricted to current user SID / SYSTEM) or Unix
// domain socket (0700 directory). NeoWarp v1 never starts a local HTTP server
// for control-plane RPC. Every frame is bounded by MaxControlMessageBytes
// before parsing.
package rpcv1
