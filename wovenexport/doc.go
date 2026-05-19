// Package wovenexport wraps the Signal Plait customer woven-export API.
//
// Four download surfaces are exposed:
//
//   - ExportSingle / OpenSingleExport - on-demand CSV of the current
//     woven state (mode=single).
//   - ExportMulti - on-demand multi-file CSV per top-category index
//     (mode=multi); the per-category CSVs are fetched separately.
//   - DownloadVersion / DownloadVersionSnapshot - previously-cut
//     immutable versions.
//   - DownloadVersionCategory - per-top-category file from a multi-mode
//     version.
//
// Every method has two shapes: a Download* variant that copies into an
// [io.Writer] and an Open* variant that returns an [io.ReadCloser] for
// callers who need finer control (streaming through multiple sinks,
// peeking at headers, etc.). The Download* shape is built on top of
// the Open* shape so behaviour stays consistent.
package wovenexport
