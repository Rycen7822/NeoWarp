// Package viewsv1 freezes version 1 of the NeoWarp ADE declarative native view
// protocol mapped by Go onto MyGo native controls with zero WebView.
//
// # Four Protocol Rules
//
//  1. Optimistic locking & Go-owned local input: discrete views carry
//     ViewID, Revision, and BaseRevision. Patches whose BaseRevision does not
//     match the host's current Revision fail with ErrStaleRevision and require
//     a full snapshot refresh. Focus, cursor, selection, and uncommitted drafts
//     for Form and Editor views are exclusively Go-owned; patches MUST NOT
//     overwrite active user drafts.
//  2. Independent append-only streaming: Agent replies and live logs use
//     StreamChunk (monotonic ChunkSeq + cumulative byte budget) without
//     BaseRevision locking.
//  3. Native chart boundary: ChartSpec supports native vector chart types
//     (line, bar, scatter, area, pie, donut, horizontal_bar, radar, radial,
//     funnel, waterfall, heatmap, gantt); complex scientific or 3D
//     visualizations are exported as PNG/SVG files via ArtifactSpec.
//  4. Forward compatibility & degradation: v1 decoders ignore unknown JSON
//     fields, tables paginate on demand (Offset/Limit/Total), and plugin
//     timeout/crash retains the static snapshot with retry/force-stop controls.
package viewsv1
