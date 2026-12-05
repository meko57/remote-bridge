package winsvc

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Local user accounts, through netapi32 directly: the password never appears on a command line.

var (
	netapi32                 = windows.NewLazySystemDLL("netapi32.dll")
	pNetUserAdd              = netapi32.NewProc("NetUserAdd")
	pNetLocalGroupAddMembers = netapi32.NewProc("NetLocalGroupAddMembers")
)

const (
	userPrivUser       = 1
	ufScript           = 0x0001
	ufDontExpirePasswd = 0x10000

	nerrUserExists   = 2224 // NERR_UserExists
	errMemberInAlias = 1378 // ERROR_MEMBER_IN_ALIAS: already in the group

	sidAdministrators = "S-1-5-32-544"
	sidRemoteDesktop  = "S-1-5-32-555"
)

type userInfo1 struct {
	Name        *uint16
	Password    *uint16
	PasswordAge uint32
	Priv        uint32
	HomeDir     *uint16
	Comment     *uint16
	Flags       uint32
	ScriptPath  *uint16
}

type localGroupMembersInfo3 struct{ DomainAndName *uint16 }

// ValidUserName checks a local account name the way Windows does (20 characters, no reserved characters).
func ValidUserName(name string) error {
	if name == "" || len(name) > 20 {
		return errors.New("hesap adı 1-20 karakter olmalı")
	}
	if strings.ContainsAny(name, "\"/\\[]:;|=,+*?<>@ ") || strings.HasSuffix(name, ".") {
		return errors.New(`hesap adında boşluk veya şu karakterler olamaz: " / \ [ ] : ; | = , + * ? < > @`)
	}
	return nil
}

// UserExists reports whether a local account of that name exists.
func UserExists(name string) bool {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	var buf *byte
	if err := windows.NetUserGetInfo(nil, n, 0, &buf); err != nil {
		return false
	}
	_ = windows.NetApiBufferFree(buf)
	return true
}

func wellKnownGroup(sid string) (string, error) {
	s, err := windows.StringToSid(sid)
	if err != nil {
		return "", err
	}
	name, _, _, err := s.LookupAccount("")
	return name, err
}

func addToGroup(sid, account string) error {
	group, err := wellKnownGroup(sid)
	if err != nil {
		return fmt.Errorf("grup bulunamadı (%s): %w", sid, err)
	}
	g, _ := windows.UTF16PtrFromString(group)
	a, _ := windows.UTF16PtrFromString(account)
	m := localGroupMembersInfo3{DomainAndName: a}
	r, _, _ := pNetLocalGroupAddMembers.Call(0, uintptr(unsafe.Pointer(g)), 3, uintptr(unsafe.Pointer(&m)), 1)
	if r != 0 && r != errMemberInAlias {
		return fmt.Errorf("%s grubuna eklenemedi (hata %d)", group, r)
	}
	return nil
}

// CreateUser adds a local account whose password never expires and puts it into the
// Remote Desktop Users group (and, if admin, into Administrators). It refuses to touch an
// account that already exists: the caller is told, and nothing is changed.
func CreateUser(name, password, comment string, admin bool) (existed bool, err error) {
	if err := ValidUserName(name); err != nil {
		return false, err
	}
	n, _ := windows.UTF16PtrFromString(name)
	pw, err := windows.UTF16PtrFromString(password)
	if err != nil {
		return false, err
	}
	c, _ := windows.UTF16PtrFromString(comment)
	info := userInfo1{Name: n, Password: pw, Priv: userPrivUser, Comment: c, Flags: ufScript | ufDontExpirePasswd}
	var parm uint32
	r, _, _ := pNetUserAdd.Call(0, 1, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&parm)))
	switch r {
	case 0:
	case nerrUserExists:
		return true, nil
	case 2245: // NERR_PasswordTooShort: the machine's password policy rejected it
		return false, errors.New("parola ilkesi (en az uzunluk/karmaşıklık) üretilen parolayı reddetti")
	default:
		return false, fmt.Errorf("hesap oluşturulamadı (netapi32 hata %d)", r)
	}
	host, _ := computerName()
	acct := name
	if host != "" {
		acct = host + `\` + name
	}
	if err := addToGroup(sidRemoteDesktop, acct); err != nil {
		return false, err
	}
	if admin {
		if err := addToGroup(sidAdministrators, acct); err != nil {
			return false, err
		}
	}
	return false, nil
}

func computerName() (string, error) {
	var buf [windows.MAX_COMPUTERNAME_LENGTH + 1]uint16
	n := uint32(len(buf))
	if err := windows.GetComputerName(&buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}
