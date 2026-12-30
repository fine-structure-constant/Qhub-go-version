package assets

import "embed"

//go:embed qoder_catalog_cn.json qoder_catalog_intl.json
var Catalogs embed.FS
