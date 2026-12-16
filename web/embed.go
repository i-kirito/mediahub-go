package webassets

import (
	"embed"
	"io/fs"
)

//go:embed static/* templates/*
var embedded embed.FS

// StaticFS returns the embedded static assets filesystem rooted at web/static.
func StaticFS() fs.FS {
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	return sub
}

// TemplatesFS returns the embedded templates filesystem rooted at web/templates.
func TemplatesFS() fs.FS {
	sub, err := fs.Sub(embedded, "templates")
	if err != nil {
		panic(err)
	}
	return sub
}
