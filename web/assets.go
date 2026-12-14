// Package web wires the embedded browser UI into the two HTTP entry points.
package web

import (
	"ptxt-nstr/internal/httpx"
	templatesfs "ptxt-nstr/internal/templates"
	staticfs "ptxt-nstr/web/static"
)

func Assets() httpx.WebAssets {
	return httpx.WebAssets{
		Templates: templatesfs.FS,
		Static:    staticfs.FS,
		Version:   staticfs.ReleaseVersion(),
	}
}
