package azimuthroot

import "embed"

// WebFS embeds the hardened static UI assets directly into the azimuth binary.
// API JSON files under /api/ are always served live from the compiler output.
//
//go:embed web/index.html web/app.js web/app.css web/tokens.css web/azimuth-mark.svg web/favicon.svg web/favicon.ico web/apple-touch-icon.png
var WebFS embed.FS
