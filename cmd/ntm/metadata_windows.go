package main

import (
	"errors"
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

func setFileModificationTime(file *os.File, modified time.Time) error {
	if modified.Year() < 1601 || modified.Year() > 9999 || modified.Nanosecond()%100 != 0 {
		return errors.New("source modification time is outside Windows FILETIME range or precision")
	}
	// Avoid UnixNano overflow for valid FILETIME dates outside 1678..2262.
	ticks := uint64(modified.Unix()+11644473600)*10000000 + uint64(modified.Nanosecond()/100)
	stamp := windows.Filetime{LowDateTime: uint32(ticks), HighDateTime: uint32(ticks >> 32)}
	err := windows.SetFileTime(windows.Handle(file.Fd()), nil, nil, &stamp)
	runtime.KeepAlive(file)
	return err
}
