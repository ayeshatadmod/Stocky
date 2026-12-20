// Package migrations embeds the SQL files so the compiled program will carry them.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
