package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

type initializationTrust struct {
	current        *windows.SID
	administrators map[string]bool
}

func initializationPrincipals() (*initializationTrust, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	group, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return nil, err
	}
	name, _, _, err := group.LookupAccount("")
	if err != nil {
		return nil, err
	}
	wide, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var buffer *byte
	var read, total uint32
	var resume uintptr
	method := windows.NewLazySystemDLL("netapi32.dll").NewProc("NetLocalGroupGetMembers")
	status, _, _ := method.Call(0, uintptr(unsafe.Pointer(wide)), 0, uintptr(unsafe.Pointer(&buffer)), 0xffffffff, uintptr(unsafe.Pointer(&read)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&resume)))
	runtime.KeepAlive(wide)
	if buffer != nil {
		defer windows.NetApiBufferFree(buffer)
	}
	if status != 0 || read > 10000 || read != total || (read != 0 && buffer == nil) {
		return nil, errors.New("cannot verify local administrator principals")
	}
	trust := &initializationTrust{current: user.User.Sid, administrators: make(map[string]bool)}
	for _, sid := range unsafe.Slice((**windows.SID)(unsafe.Pointer(buffer)), int(read)) {
		if sid == nil {
			return nil, errors.New("invalid administrator principal")
		}
		trust.administrators[sid.String()] = true
	}
	return trust, nil
}

func trustedSetupSID(sid *windows.SID, trust *initializationTrust) bool {
	return sid != nil && (sid.Equals(trust.current) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || trust.administrators[sid.String()])
}

func checkSetupACL(sd *windows.SECURITY_DESCRIPTOR, trust *initializationTrust, mask windows.ACCESS_MASK, strict bool) error {
	if sd == nil {
		return errors.New("missing initialization security descriptor")
	}
	defer func() { runtime.KeepAlive(sd) }()
	owner, _, err := sd.Owner()
	if err != nil || !trustedSetupSID(owner, trust) {
		return errors.New("initialization ancestor has an untrusted owner")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("initialization directory has no protective DACL")
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("unsupported initialization DACL entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if trustedSetupSID(sid, trust) {
			continue
		}
		// OWNER RIGHTS follows this object's owner, which was validated above.
		if sid.IsWellKnown(windows.WinCreatorOwnerRightsSid) {
			continue
		}
		if !strict && sid.IsWellKnown(windows.WinCreatorOwnerSid) && ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if strict || ace.Mask&mask != 0 {
			return errors.New("initialization directory grants unsafe access to another principal")
		}
	}
	return nil
}

func validateInitializationAncestors(path string) error {
	if strings.HasPrefix(path, `\\`) {
		return errors.New("native Windows initialization requires local storage")
	}
	trust, err := initializationPrincipals()
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(path) + string(os.PathSeparator)
	// The OS volume root is trusted. Check all children up to the private parent.
	for current := path; !strings.EqualFold(current, volume); current = filepath.Dir(current) {
		sd, err := windows.GetNamedSecurityInfo(current, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			return err
		}
		mask := windows.ACCESS_MASK(windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_ALL | windows.GENERIC_WRITE | 0x40 | 0x2)
		if current == path {
			mask |= 0x4 | 0x10 | 0x100
		}
		if err := checkSetupACL(sd, trust, mask, false); err != nil {
			return err
		}
	}
	return nil
}

func protectNewInitializationDirectory(path string, file *os.File) error {
	trust, err := initializationPrincipals()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + trust.current.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("cannot construct private initialization DACL")
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var actual, expected windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(handle, &actual) != nil || windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &expected) != nil || actual.VolumeSerialNumber != expected.VolumeSerialNumber || actual.FileIndexHigh != expected.FileIndexHigh || actual.FileIndexLow != expected.FileIndexLow || actual.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("initialization directory handle changed")
	}
	if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	runtime.KeepAlive(sd)
	protected, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := protected.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("initialization DACL inheritance is not protected")
	}
	return checkSetupACL(protected, trust, 0, true)
}
