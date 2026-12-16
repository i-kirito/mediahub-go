package migrations

import (
	"embed"
	"io/fs"
)

//go:embed mediahub/*.sql
var mediahubEmbedded embed.FS

//go:embed telemetry/*.sql
var telemetryEmbedded embed.FS

// MediaHubFS returns the embedded SQL migrations for mediahub.db.
func MediaHubFS() fs.FS {
	sub, err := fs.Sub(mediahubEmbedded, "mediahub")
	if err != nil {
		panic(err)
	}
	return sub
}

// TelemetryFS returns the embedded SQL migrations for telemetry.db.
func TelemetryFS() fs.FS {
	sub, err := fs.Sub(telemetryEmbedded, "telemetry")
	if err != nil {
		panic(err)
	}
	return sub
}
