//go:build windows && amd64 && comlauncher

package update

import _ "embed"

//go:embed launcher-amd64.com
var embeddedComLauncher []byte
