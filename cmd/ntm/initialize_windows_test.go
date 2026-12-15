package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsInitializationProtectsKeysAndRejectsUnsafeParent(t *testing.T) {
	input := initializationFixture(t)
	result, err := initializeNode(input, []byte("synthetic initialization password"))
	if err != nil {
		t.Fatal(err)
	}
	trust, err := initializationPrincipals()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tls.key", "admin.hash"} {
		sd, err := windows.GetNamedSecurityInfo(filepath.Join(filepath.Dir(result.ConfigPath), name), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkSetupACL(sd, trust, 0, true); err != nil {
			t.Fatal("private file inherited unsafe rights", name, err)
		}
	}
	unsafeParent := filepath.Join(filepath.Dir(input.Directory), "unsafe-parent")
	if err := os.Mkdir(unsafeParent, 0700); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;" + trust.current.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(unsafeParent, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	input.Directory = filepath.Join(unsafeParent, "must-not-exist")
	if _, err := initializeNode(input, []byte("synthetic initialization password")); err == nil {
		t.Fatal("unsafe namespace parent accepted")
	}
	if _, err := os.Lstat(input.Directory); !os.IsNotExist(err) {
		t.Fatal("unsafe initialization wrote node storage", err)
	}
}
