// Package all links every extension's helper into vos: each helper package
// (internal/extensions/<id>) registers itself from its init function, and
// cmd/vos imports this package for its side effects. So does Apps
// (internal/userapps), the built-in shortcut owner `apps`.
package all

import (
	_ "github.com/jasperaelvoet/vaporos/internal/extensions/coolercontrol"
	_ "github.com/jasperaelvoet/vaporos/internal/extensions/starcitizen"
	_ "github.com/jasperaelvoet/vaporos/internal/extensions/truckersmp"
	_ "github.com/jasperaelvoet/vaporos/internal/userapps"
)
