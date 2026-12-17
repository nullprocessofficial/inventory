package static

import "embed"

// FS embeds all static assets (CSS, JS, images, icons).
//go:embed app.css app.js
var FS embed.FS
