// Package synoacl reads Synology's version1 xattr ABI without changing ACLs.
// It is a conservative privacy policy, not a general Windows access evaluator.
// ABI references and limitations: docs/SYNOLOGY.md.
package synoacl

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	InheritedAttribute        = "system.syno_acl_inherit"
	MaxEntries                = 64
	MaxBytes                  = 4 + MaxEntries*20
	UndefinedID               = ^uint32(0)
	User               uint16 = 0x04
	Group              uint16 = 0x08
	Everyone           uint16 = 0x10
	Owner              uint16 = 0x20
	Authenticated      uint16 = 0x40
	System             uint16 = 0x80
	knownPermissions   uint32 = 0x7fcf
	Read               uint32 = 0x0004
	Write              uint32 = 0x0002
	Execute            uint32 = 0x0001
)

var ErrFormat = errors.New("unsupported Synology ACL representation")
var ErrUnsafe = errors.New("ACL is not private to the service and explicitly trusted NAS operators")

type Entry struct {
	Principal   uint16
	Allow       bool
	ID          uint32
	Permissions uint32
	Inherit     uint16
	Level       uint32
}

type ACL struct{ entries []Entry }

// Parse accepts the amd64 C ABI:4-byte header and20-byte entries. Padding
// contains no permission information and may be uninitialized by the kernel;
// it is never retained, hashed, logged or treated as a permission flag.
func Parse(data []byte) (ACL, error) {
	if len(data) < 4 || len(data) > MaxBytes || (len(data)-4)%20 != 0 || binary.LittleEndian.Uint16(data) != 1 {
		return ACL{}, ErrFormat
	}
	a := ACL{entries: make([]Entry, 0, (len(data)-4)/20)}
	for offset := 4; offset < len(data); offset += 20 {
		v := data[offset : offset+20]
		tag := binary.LittleEndian.Uint16(v)
		principal := tag & 0xfc
		if tag&^uint16(0xff) != 0 || tag&3 != 1 && tag&3 != 2 || principal == 0 || principal&(principal-1) != 0 {
			return ACL{}, ErrFormat
		}
		e := Entry{Principal: principal, Allow: tag&3 == 2, Permissions: binary.LittleEndian.Uint32(v[4:]),
			Inherit: binary.LittleEndian.Uint16(v[8:]), ID: binary.LittleEndian.Uint32(v[12:]), Level: binary.LittleEndian.Uint32(v[16:])}
		if e.Permissions & ^knownPermissions != 0 || e.Inherit & ^uint16(15) != 0 || e.Level > 64 ||
			((e.Principal == User || e.Principal == Group) == (e.ID == UndefinedID)) {
			return ACL{}, ErrFormat
		}
		a.entries = append(a.entries, e)
	}
	return a, nil
}

func (a ACL) Entries() []Entry { return append([]Entry(nil), a.entries...) }

// Fingerprint preserves order and every permission/inheritance field, while
// excluding ABI padding. Never compare raw xattr bytes for a stable ACL digest.
func (a ACL) Fingerprint() string {
	data := make([]byte, 4+20*len(a.entries))
	binary.LittleEndian.PutUint16(data, 1)
	for i, e := range a.entries {
		v := data[4+i*20:]
		tag := e.Principal | 1
		if e.Allow {
			tag = e.Principal | 2
		}
		binary.LittleEndian.PutUint16(v, tag)
		binary.LittleEndian.PutUint32(v[4:], e.Permissions)
		binary.LittleEndian.PutUint16(v[8:], e.Inherit)
		binary.LittleEndian.PutUint32(v[12:], e.ID)
		binary.LittleEndian.PutUint32(v[16:], e.Level)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Policy's operators are explicitly configured NAS administrator identities,
// not accounts discovered from a file's ACL. The service's actual OS groups
// must be supplied separately. Membership does not establish trust: a group
// must also be explicitly trusted. Deployment must verify and monitor its
// host membership; this policy cannot freeze group membership.
type Policy struct {
	service                      uint32
	users, groups, serviceGroups map[uint32]bool
}

func NewPolicy(service uint32, serviceGroups, operatorUsers, operatorGroups []uint32) (Policy, error) {
	p := Policy{service: service, users: map[uint32]bool{service: true}, groups: map[uint32]bool{}, serviceGroups: map[uint32]bool{}}
	if service == 0 || service == UndefinedID || len(serviceGroups) > 16 || len(operatorUsers) > 16 || len(operatorGroups) > 16 {
		return Policy{}, ErrUnsafe
	}
	for _, input := range []struct {
		ids []uint32
		dst map[uint32]bool
	}{
		{serviceGroups, p.serviceGroups}, {operatorUsers, p.users}, {operatorGroups, p.groups},
	} {
		seen := map[uint32]bool{}
		for _, id := range input.ids {
			if id == UndefinedID || seen[id] {
				return Policy{}, ErrUnsafe
			}
			seen[id] = true
			input.dst[id] = true
		}
	}
	return p, nil
}

// Check fails closed for ANY grant to an untrusted identity, including grants
// marked inherit-only: those could expose subsequently created staging files.
// Deny ordering is deliberately conservative. Any applicable denial of the
// required access rejects the policy rather than attempting a Windows override.
// This does not grant OS access; ordinary open/write/link calls still decide it.
func (p Policy) Check(a ACL, owner uint32, directory bool) error {
	if p.service == 0 || owner != p.service || len(a.entries) == 0 {
		return ErrUnsafe
	}
	required := Read | Write
	if directory {
		required |= Execute
	}
	var allowed uint32
	for _, e := range a.entries {
		trusted, applies := false, false
		switch e.Principal {
		case User:
			trusted = p.users[e.ID]
			applies = e.ID == p.service
		case Group:
			trusted = p.groups[e.ID]
			applies = p.serviceGroups[e.ID]
		case Owner:
			trusted = true
			applies = true
		case Everyone, Authenticated:
			applies = true
		}
		if e.Allow && e.Permissions != 0 && !trusted {
			return ErrUnsafe
		}
		if e.Inherit&1 != 0 {
			continue
		}
		if applies {
			if !e.Allow && e.Permissions&required != 0 {
				return ErrUnsafe
			}
			if e.Allow {
				allowed |= e.Permissions
			}
		}
	}
	if allowed&required != required {
		return ErrUnsafe
	}
	return nil
}
