// Package files keeps the files that participants share: images (PNG, JPEG, GIF, WebP)
// and UTF-8 text. It holds no conversation logic and knows nothing about the store; the
// core records each file in the shared_file table.
//
// The files live only in the private data directory:
//
//	files/                        mode 0700
//	files/<32 hex>.<extension>    one stored file, mode 0400
//	files/incoming/<64 hex>.part  one upload in progress, mode 0600
//
// Every name comes from the core: a staging key is a digest that the core derives, and a
// stored file gets a random name. Each name is checked against a fixed pattern before it
// is joined to a path, so no client text, such as the display name of a file, reaches a
// path. Files are opened without following symbolic links and checked on the open handle.
//
// Sniff decides the kind of a file from its content and applies the caps in
// internal/wire. Append and Adopt receive an upload chunk by chunk, OpenBlob and Path find
// a stored file, Remove deletes files, and Sweep deletes what is older than
// wire.MaxFileAge or what an interrupted upload left behind. Sweep takes the current time
// as an argument, so tests can fix it.
package files
