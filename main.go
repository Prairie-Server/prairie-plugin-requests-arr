// Command prairie-plugin-requests-arr implements the Prairie request_router.v1
// capability for multi-instance Sonarr/Radarr.
package main

import (
	_ "embed"

	"github.com/prairie-server/prairie-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/prairie-server/prairie-plugin-requests-arr/internal/router"
)

var version string

//go:embed manifest.json
var manifestJSON []byte

func main() {
	runtime.ServeManifest(manifestJSON, version, runtime.CapabilityServers{
		RequestRouter: router.New(),
	})
}
