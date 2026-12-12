// Package runnerv1 freezes version 1 of the NeoWarp runner wire protocol used
// between the GUI/daemon and neowarp-runner / neowarp-pty-runner over a single
// byte stream (wsl.exe stdio, named pipe, SSH channel).
//
// # Framing
//
// Every message is one frame: an 8-byte big-endian header followed by Length
// payload bytes.
//
//	offset 0  uint8   Version (= Version1)
//	offset 1  uint8   Kind    (Control, Data, Mirror, Close)
//	offset 2  uint16  Channel
//	offset 4  uint32  Length  (<= MaxFrameBytes)
//
// Frames are written whole; writers serialize frames on the stream. Decoders
// reject unknown versions or kinds, oversize lengths (before reading the
// payload), and truncated input.
//
// # Channels
//
// Channel 0 (ChannelControl) carries only Control frames, each one JSON-RPC 2.0
// message. Channels 1-15 are reserved. Dynamic channels (>= ChannelFirstDynamic)
// are allocated by the requester and passed in request params (fs.read,
// git.diff, job.start, pty.attach); the runner answers CodeChannelInUse if the
// channel is busy. Bulk bytes (file contents, diffs, process output, terminal
// state) travel only in Data/Mirror frames, never Base64 inside JSON. A stream
// longer than MaxFrameBytes is split across consecutive Data frames. The
// producer ends a stream with one Close frame (optional UTF-8 reason payload);
// the channel ID may be reused once the consumer has seen Close.
//
// # Terminal mirror ordering
//
// Each attached terminal client owns one session channel. Runner-to-client it
// carries Mirror frames; client-to-runner it carries raw PTY input as Data
// frames. Resize and Mirror frames share this one ordered channel per session:
// a pty.resize takes effect at the next Mirror frame on the session channel,
// whose header carries the new Cols/Rows, and a client renders every frame only
// with the dimensions in that frame's header. See MirrorFrame and MirrorCursor.
package runnerv1
