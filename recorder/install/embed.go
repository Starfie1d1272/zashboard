// Package install exposes the existing verified desktop installer scripts.
package install

import _ "embed"

//go:embed install.sh
var Unix []byte

//go:embed install.ps1
var Windows []byte
