//go:build !linux && !darwin && !windows

package main

import (
	"errors"
	"os"
)

func windowsRouteRoot() (string, error)                     { return "", errors.New("unsupported native route OS") }
func routePrivileged() bool                                 { return false }
func routeCurrentOwner() (string, error)                    { return "", errors.New("unsupported native route OS") }
func routeValidOwner(string) bool                           { return false }
func routeCheckAncestors(string) error                      { return errors.New("unsupported native route OS") }
func routeCheckAccess(string, string, routeRole, bool) bool { return false }
func routePrepareFile(*os.File, string, string, routeRole) error {
	return errors.New("unsupported native route OS")
}
func routeSyncDirectory(string) error { return errors.New("unsupported native route OS") }
