//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func canonicalRecorderReceiptConfig() (string, error) {
	root, e := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
	if e != nil || !filepath.IsAbs(root) {
		return "", errors.New("recorder config path unavailable")
	}
	dir := filepath.Join(root, "zashboard-recorder")
	info, e := os.Lstat(dir)
	if e != nil {
		return "", e
	}
	user, e := currentSID()
	if e != nil || !info.IsDir() || !safeWindowsState(root, user, false) || !safeWindowsState(dir, user, true) {
		return "", errors.New("recorder config directory not private")
	}
	return privateRecorderConfigFile(dir)
}
