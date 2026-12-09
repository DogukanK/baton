// Package assets embeds baton's images.
package assets

import _ "embed"

// IconTemplate is the menu bar glyph (16 pt at 2x), black on transparent for macOS template rendering.
//
//go:embed icon-template.png
var IconTemplate []byte
