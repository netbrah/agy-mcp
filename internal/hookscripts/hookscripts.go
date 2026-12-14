// Package hookscripts embeds the agy hook scripts the installer writes (SPEC.md).
// notify.sh is owned by piece "notify", steer.sh by piece "steer", this file by "surface".
package hookscripts

import _ "embed"

//go:embed notify.sh
var Notify []byte

//go:embed steer.sh
var Steer []byte
