package synoacl

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"
)

// Version1 three-entry ACL regression fixture: trusted operator group/user
// and service writer group. No personal names, paths or raw execution log.
const observed = "010000000a000000cf37000006000000650000000100000006000000cf3700000600000002040000010000000a000000cf370000060000000000010001000000"

func blob(t *testing.T) []byte {
	t.Helper()
	v, e := hex.DecodeString(observed)
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func policy(t *testing.T) Policy {
	t.Helper()
	p, e := NewPolicy(61042, []uint32{61042, 65536}, []uint32{1026}, []uint32{101, 65536})
	if e != nil {
		t.Fatal(e)
	}
	return p
}

func TestObservedInheritedACL(t *testing.T) {
	a, err := Parse(blob(t))
	if err != nil {
		t.Fatal(err)
	}
	entries := a.Entries()
	if len(entries) != 3 {
		t.Fatal(entries)
	}
	for i, want := range []Entry{{Group, true, 101, 0x37cf, 6, 1}, {User, true, 1026, 0x37cf, 6, 1}, {Group, true, 65536, 0x37cf, 6, 1}} {
		if entries[i] != want {
			t.Fatalf("entry%d differs: %+v", i, entries[i])
		}
	}
	if err := policy(t).Check(a, 61042, true); err != nil {
		t.Fatal(err)
	}
	if err := policy(t).Check(a, 61042, false); err != nil {
		t.Fatal(err)
	}
	if err := policy(t).Check(a, 0, true); !errors.Is(err, ErrUnsafe) {
		t.Fatal("foreign owner accepted")
	}
	entries[0].ID = 999
	if a.Entries()[0].ID != 101 {
		t.Fatal("mutable ACL entry slice")
	}
}

func TestMalformedRepresentationsFailClosed(t *testing.T) {
	cases := map[string][]byte{"empty": nil, "short": {1, 0}, "truncated": blob(t)[:63], "too_many": make([]byte, MaxBytes+20)}
	changes := map[string]func([]byte){
		"version": func(v []byte) { v[0] = 2 }, "action": func(v []byte) { v[4] = 11 },
		"missing_action": func(v []byte) { v[4] = 8 }, "two_principals": func(v []byte) { v[4] = 14 },
		"unknown_tag": func(v []byte) { v[5] = 1 }, "unknown_permission": func(v []byte) { v[8] |= 16 },
		"unknown_inheritance": func(v []byte) { v[12] = 16 }, "overdepth": func(v []byte) { v[20] = 65 },
		"undefined_group":  func(v []byte) { binary.LittleEndian.PutUint32(v[16:], UndefinedID) },
		"defined_everyone": func(v []byte) { binary.LittleEndian.PutUint16(v[4:], Everyone|2) },
	}
	for name, change := range changes {
		v := blob(t)
		change(v)
		cases[name] = v
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(v); !errors.Is(err, ErrFormat) {
				t.Fatal("malformed ACL accepted")
			}
		})
	}
}

func TestPaddingIsNotPermissionDataButEverySemanticFieldIs(t *testing.T) {
	original, _ := Parse(blob(t))
	v := blob(t)
	for _, i := range []int{2, 3, 6, 7, 14, 15, 26, 27, 34, 35, 46, 47, 54, 55} {
		v[i] = 0xa5
	}
	a, err := Parse(v)
	if err != nil || a.Fingerprint() != original.Fingerprint() {
		t.Fatal("ABI padding changes semantic digest")
	}
	for _, offset := range []int{4, 8, 12, 16, 20, 24, 28, 32, 36, 40} {
		v := blob(t)
		v[offset] ^= 1
		if a, err := Parse(v); err == nil && a.Fingerprint() == original.Fingerprint() {
			t.Fatalf("semantic field%d ignored", offset)
		}
	}
}

func encoded(entries ...Entry) []byte {
	v := make([]byte, 4+20*len(entries))
	binary.LittleEndian.PutUint16(v, 1)
	for i, e := range entries {
		row := v[4+i*20:]
		action := uint16(1)
		if e.Allow {
			action = 2
		}
		binary.LittleEndian.PutUint16(row, e.Principal|action)
		binary.LittleEndian.PutUint32(row[4:], e.Permissions)
		binary.LittleEndian.PutUint16(row[8:], e.Inherit)
		binary.LittleEndian.PutUint32(row[12:], e.ID)
		binary.LittleEndian.PutUint32(row[16:], e.Level)
	}
	return v
}

func TestUntrustedGrantsAndApplicableDenialsAreRejected(t *testing.T) {
	service := Entry{Principal: User, Allow: true, ID: 61042, Permissions: Read | Write | Execute}
	cases := map[string][]Entry{
		"everyone":              {service, {Principal: Everyone, Allow: true, ID: UndefinedID, Permissions: Read}},
		"authenticated":         {service, {Principal: Authenticated, Allow: true, ID: UndefinedID, Permissions: Write}},
		"foreign_user":          {service, {Principal: User, Allow: true, ID: 900, Permissions: Read}},
		"foreign_group":         {service, {Principal: Group, Allow: true, ID: 100, Permissions: Read}},
		"inherit_only_world":    {service, {Principal: Everyone, Allow: true, ID: UndefinedID, Permissions: Write, Inherit: 1}},
		"deny_service":          {service, {Principal: User, ID: 61042, Permissions: Write}},
		"deny_everyone":         {service, {Principal: Everyone, ID: UndefinedID, Permissions: Read}},
		"deny_group":            {service, {Principal: Group, ID: 65536, Permissions: Execute}},
		"no_access":             {{Principal: Group, Allow: true, ID: 101, Permissions: Read | Write | Execute}},
		"missing_write":         {{Principal: User, Allow: true, ID: 61042, Permissions: Read}},
		"only_inherited_future": {{Principal: User, Allow: true, ID: 61042, Permissions: 7, Inherit: 1}},
		"empty":                 {},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			a, err := Parse(encoded(entries...))
			if err != nil {
				t.Fatal(err)
			}
			if !errors.Is(policy(t).Check(a, 61042, true), ErrUnsafe) {
				t.Fatal("unsafe grant accepted")
			}
		})
	}
	for _, e := range []Entry{service, {Principal: Owner, Allow: true, ID: UndefinedID, Permissions: 7}} {
		a, err := Parse(encoded(e))
		if err != nil || policy(t).Check(a, 61042, true) != nil {
			t.Fatal("private service grant rejected", err)
		}
	}
}

func TestTrustCannotBeInferredFromTheACLOrMutatedInput(t *testing.T) {
	a, _ := Parse(blob(t))
	users, groups := []uint32{1026}, []uint32{101, 65536}
	p, err := NewPolicy(61042, []uint32{61042, 65536}, users, groups)
	if err != nil {
		t.Fatal(err)
	}
	users[0] = 0
	groups[0] = 100
	if p.Check(a, 61042, true) != nil {
		t.Fatal("policy aliased caller lists")
	}
	p, _ = NewPolicy(61042, []uint32{61042, 65536}, []uint32{1026}, []uint32{101})
	if !errors.Is(p.Check(a, 61042, true), ErrUnsafe) {
		t.Fatal("service group was implicitly trusted")
	}
	p, _ = NewPolicy(61042, []uint32{61042}, []uint32{1026}, []uint32{101, 65536})
	if !errors.Is(p.Check(a, 61042, true), ErrUnsafe) {
		t.Fatal("operator group misused as service group")
	}
	p, _ = NewPolicy(61042, []uint32{65536}, nil, []uint32{101})
	if !errors.Is(p.Check(a, 61042, true), ErrUnsafe) {
		t.Fatal("ACL introduced a new trusted user")
	}
	for _, id := range []uint32{0, UndefinedID} {
		if _, err := NewPolicy(id, nil, nil, nil); err == nil {
			t.Fatal("invalid service identity")
		}
	}
	if _, err := NewPolicy(61042, []uint32{65536, 65536}, nil, nil); err == nil {
		t.Fatal("duplicate group")
	}
}

func FuzzParse(f *testing.F) {
	v, _ := hex.DecodeString(observed)
	f.Add(v)
	f.Add([]byte{1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		a, err := Parse(data)
		if err != nil {
			return
		}
		if len(a.Entries()) > MaxEntries {
			t.Fatal("entry budget bypass")
		}
		_ = a.Fingerprint()
	})
}
