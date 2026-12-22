package web

import "embed"

// publicFiles holds the embedded control panel. Everything is served from the
// binary, so the router needs no extra files besides the config.
//
//go:embed public
var publicFiles embed.FS
