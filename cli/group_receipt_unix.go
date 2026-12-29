//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
)

func canonicalRecorderReceiptConfig() (string, error) {
	root, e := os.UserConfigDir()
	if e != nil || !filepath.IsAbs(root) {
		return "", errors.New("recorder config path unavailable")
	}
	dir := filepath.Join(root, "zashboard-recorder")
	if e = stateDirectory(dir, false); e != nil {
		return "", e
	}
	return privateRecorderConfigFile(dir)
}
