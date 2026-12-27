// Package migrations містить схему бази бота; її застосовує сам бот під час запуску.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
