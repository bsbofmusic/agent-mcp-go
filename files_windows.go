package main

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A local Windows filesystem has no POSIX FIFO open semantics. Callers keep
// their os.Root and post-open type/identity checks.
const nonblockReadFlag = 0

func tryLockLedgerFile(file *os.File) error {
	// Windows permits locking beyond EOF, so a one-byte range also covers
	// the initially empty lock file. Each instance opens the same file.
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errLedgerLocked
	}
	return err
}

func unlockLedgerFile(file *os.File) {
	_ = windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &windows.Overlapped{})
}

// Inherited staging permissions may differ from an existing file's explicit
// ACL. Refuse such replacements before writing and recheck before rename.
func checkReplacementACL(parent *os.Root, name string, staged *os.File) error {
	info, err := parent.Lstat(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errReplacementACL
	}
	target, _, err := openRootRegularFile(parent, name, info)
	if err != nil {
		return err
	}
	defer target.Close()
	const flags = windows.OWNER_SECURITY_INFORMATION | windows.GROUP_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION
	original, err := windows.GetSecurityInfo(windows.Handle(target.Fd()), windows.SE_FILE_OBJECT, flags)
	if err != nil {
		return err
	}
	replacement, err := windows.GetSecurityInfo(windows.Handle(staged.Fd()), windows.SE_FILE_OBJECT, flags)
	if err != nil {
		return err
	}
	if sddl := original.String(); sddl == "" || sddl != replacement.String() {
		return errReplacementACL
	}
	return nil
}

func replaceRootFile(parent *os.Root, staged, destination string) error {
	info, err := parent.Lstat(staged)
	if err != nil {
		return err
	}
	file, _, err := openRootRegularFile(parent, staged, info)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := checkReplacementACL(parent, destination, file); err != nil {
		return err
	}
	return parent.Rename(staged, destination)
}

func initSecurityAttributes(inherit string) (*windows.SecurityAttributes, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;" + inherit + ";FA;;;" + sid + ")")
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func createInitDir(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sa, err := initSecurityAttributes("OICI")
	if err != nil {
		return err
	}
	return windows.CreateDirectory(name, sa)
}

func openInitFile(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa, err := initSecurityAttributes("")
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

func readPrivateTokenFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("bearer token file must be a regular file")
	}
	if err := checkTokenACL(windows.Handle(f.Fd())); err != nil {
		return nil, fmt.Errorf("bearer token file must be owned by the server account with a private ACL: %w", err)
	}
	return readBoundedTokenFile(f)
}

// Check the same handle we will read. Windows' FileMode cannot show ACLs.
func checkTokenACL(handle windows.Handle) error {
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !owner.Equals(user.User.Sid) {
		return errors.New("the owner is not the current user")
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if dacl == nil {
		return errors.New("null DACL grants everyone access")
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("unsupported access rule in token DACL")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(owner) && !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			return errors.New("DACL grants access to another principal")
		}
	}
	return nil
}
