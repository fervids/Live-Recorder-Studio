//go:build !windows

package server

import "errors"

func pickFolder(string) (string, bool, error) {
	return "", false, errors.New("the folder picker is only available on Windows")
}
