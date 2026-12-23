//go:build !linux && !windows

package main

import "errors"

func verifyReadOnlyMount(string) error {
	return errors.New("extra read-only share mounts require Linux")
}
