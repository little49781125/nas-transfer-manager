package synoacl

import (
	"os"

	"golang.org/x/sys/unix"
)

// ReadInherited asks the kernel for the combined explicit+inherited ACL of an
// already held FD. No path lookup, external executable, noperm or ACL mutation.
// Missing/denied/unsupported attributes are returned as errors, never as grants.
func ReadInherited(file *os.File) (ACL, error) {
	if file == nil {
		return ACL{}, ErrFormat
	}
	data := make([]byte, MaxBytes)
	n, err := unix.Fgetxattr(int(file.Fd()), InheritedAttribute, data)
	if err != nil {
		return ACL{}, err
	}
	if n < 0 || n > len(data) {
		return ACL{}, ErrFormat
	}
	return Parse(data[:n])
}
