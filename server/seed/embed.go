// Package seed embeds the reference data loaded by `server seed`: translations and the
// plant species thresholds. Seeding is safe to re-run after every deploy.
package seed

import "embed"

// FS holds i18n/*.json and species.json.
//
//go:embed i18n/*.json species.json
var FS embed.FS
