//go:build !linux

package main

import "os"

func reserveStageWindow(_ *os.File, _, _ int64) error { return nil }
