package core

import "sync/atomic"

// Dimensions describes a terminal grid in cells and optional cell pixel sizes.
type Dimensions struct {
	Cols       int `json:"cols"`
	Rows       int `json:"rows"`
	CellWidth  int `json:"cell_width"`
	CellHeight int `json:"cell_height"`
}

// LiveHandles reports process-wide live handle counts for headless terminal
// objects, aiding leak detection in tests and runtime diagnostics.
type LiveHandles struct {
	Sessions int64 `json:"sessions"`
	VTs      int64 `json:"vts"`
	Mirrors  int64 `json:"mirrors"`
	PTYs     int64 `json:"ptys"`
}

var liveHandles struct {
	sessions atomic.Int64
	vts      atomic.Int64
	mirrors  atomic.Int64
	ptys     atomic.Int64
}

// LiveStats returns a snapshot of process-wide live headless handles.
func LiveStats() LiveHandles {
	return LiveHandles{
		Sessions: liveHandles.sessions.Load(),
		VTs:      liveHandles.vts.Load(),
		Mirrors:  liveHandles.mirrors.Load(),
		PTYs:     liveHandles.ptys.Load(),
	}
}

// MirrorStats reports per-mirror counters for diagnostics and backpressure
// visibility.
type MirrorStats struct {
	SessionID          string     `json:"session_id"`
	Epoch              uint64     `json:"epoch"`
	Sequence           uint64     `json:"sequence"`
	Dimensions         Dimensions `json:"dimensions"`
	Dirty              bool       `json:"dirty"`
	Closed             bool       `json:"closed"`
	QueuedFrames       int        `json:"queued_frames"`
	QueuedBytes        int        `json:"queued_bytes"`
	FramesEmitted      uint64     `json:"frames_emitted"`
	FullRestarts       uint64     `json:"full_restarts"`
	ResizeBarriers     uint64     `json:"resize_barriers"`
	SlowConsumerResets uint64     `json:"slow_consumer_resets"`
	BytesEmitted       uint64     `json:"bytes_emitted"`
}

// Diagnostics summarizes live resource usage, queue occupancy, Mirror activity,
// and handle counts for a single headless Session.
type Diagnostics struct {
	SessionID  string     `json:"session_id"`
	Closed     bool       `json:"closed"`
	PTYBackend string     `json:"pty_backend"`
	Dimensions Dimensions `json:"dimensions"`

	ScrollbackRows  int   `json:"scrollback_rows"`
	ScrollbackLimit int   `json:"scrollback_limit"`
	ImageLimit      int64 `json:"image_limit"`

	InputQueuedBytes    int         `json:"input_queued_bytes"`
	InputQueuedItems    int         `json:"input_queued_items"`
	InputHighWaterBytes int         `json:"input_high_water_bytes"`
	InputDroppedBytes   uint64      `json:"input_dropped_bytes"`
	InputCanceledBytes  uint64      `json:"input_canceled_bytes"`
	InputBackpressure   uint64      `json:"input_backpressure_waits"`
	PrioritySentCount   uint64      `json:"priority_sent_count"`
	QueryQueuedBytes    int         `json:"query_queued_bytes"`
	QueryQueuedItems    int         `json:"query_queued_items"`
	QueryHighWaterBytes int         `json:"query_high_water_bytes"`
	QueryFloodDrops     uint64      `json:"query_flood_drops"`
	ActiveMirrors       int         `json:"active_mirrors"`
	FramesEmitted       uint64      `json:"frames_emitted"`
	FullRestarts        uint64      `json:"full_restarts"`
	ResizeBarriers      uint64      `json:"resize_barriers"`
	SlowConsumerResets  uint64      `json:"slow_consumer_resets"`
	MirrorBytesEmitted  uint64      `json:"mirror_bytes_emitted"`
	DirtyGen            uint64      `json:"dirty_gen"`
	SyncOutputHeld      bool        `json:"sync_output_held"`
	LiveHandles         LiveHandles `json:"live_handles"`
}
