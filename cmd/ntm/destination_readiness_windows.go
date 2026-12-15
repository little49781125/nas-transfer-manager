package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func directoryWriteAccess(file *os.File) error {
	if file == nil {
		return os.ErrPermission
	}
	var name [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(file.Fd()), &name[0], uint32(len(name)), 0)
	if err != nil || n == 0 || n >= uint32(len(name)) {
		return os.ErrPermission
	}
	path, err := windows.UTF16PtrFromString(windows.UTF16ToString(name[:n]))
	if err != nil {
		return err
	}
	// On a directory these rights mean add-file, add-subdirectory and traverse.
	// OPEN_EXISTING requests access to the directory; it creates no test object.
	handle, err := windows.CreateFile(path, windows.FILE_WRITE_DATA|windows.FILE_APPEND_DATA|windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	opened := os.NewFile(uintptr(handle), "destination-access")
	defer opened.Close()
	want, wantErr := file.Stat()
	got, gotErr := opened.Stat()
	var info windows.ByHandleFileInformation
	if wantErr != nil || gotErr != nil || !got.IsDir() || !os.SameFile(want, got) ||
		windows.GetFileInformationByHandle(handle, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return os.ErrPermission
	}
	return nil
}
