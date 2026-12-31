package migrations

import "embed"

// Files contains the SQL shipped with the application binary.
//
//go:embed *.sql
var Files embed.FS
