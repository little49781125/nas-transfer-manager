//go:build !linux

package synoacl

import "os"

func ReadInherited(_ *os.File) (ACL, error) { return ACL{}, ErrFormat }
