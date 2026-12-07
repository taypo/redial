// Package skills carries the agent skill shipped with redial.
package skills

import "embed"

// FS holds the redial skill under redial/.
//
//go:embed redial
var FS embed.FS
