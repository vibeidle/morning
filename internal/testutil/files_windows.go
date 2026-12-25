package testutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Disable inherited backup/restore bypass once in this test process so ACL fixtures exercise ordinary access checks.
var disableReadBypass = sync.OnceValue(func() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
		key, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		var luid windows.LUID
		if err := windows.LookupPrivilegeValue(nil, key, &luid); err != nil {
			return err
		}
		state := windows.Tokenprivileges{PrivilegeCount: 1, Privileges: [1]windows.LUIDAndAttributes{{Luid: luid}}}
		if err := windows.AdjustTokenPrivileges(token, false, &state, 0, nil, nil); err != nil && !errors.Is(err, windows.ERROR_NOT_ALL_ASSIGNED) {
			return err
		}
	}
	return nil
})

// DenyRead denies data/list access while retaining the fixture's bytes, timestamps and identity.
// It denies access to children too because Windows traversal privileges can bypass a denied parent.
func DenyRead(t *testing.T, path string) func() {
	t.Helper()
	if err := disableReadBypass(); err != nil {
		t.Fatal(err)
	}
	var paths []string
	if err := filepath.WalkDir(path, func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		paths = append(paths, name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var restores []func()
	for _, name := range slices.Backward(paths) {
		restores = append(restores, denyPathRead(t, name))
	}
	return func() {
		for _, restore := range slices.Backward(restores) {
			restore()
		}
	}
}

// denyPathRead also changes the mode so stat-based observers detect the permission change as they do on Unix.
func denyPathRead(t *testing.T, path string) func() {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	original, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	var flags windows.SECURITY_INFORMATION = windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	if control&windows.SE_DACL_PROTECTED != 0 {
		flags = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	restore := sync.OnceFunc(func() {
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, nil, nil, original, nil); err != nil {
			t.Error(err)
		}
		runtime.KeepAlive(sd)
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(restore)
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	denied, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_READ_DATA, AccessMode: windows.DENY_ACCESS,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid)},
	}}, original)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, denied, nil); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(user)
	return restore
}

// DenyWrite denies creating files or subdirectories in dir until restore or test cleanup.
func DenyWrite(t *testing.T, dir string) func() {
	t.Helper()
	if err := disableReadBypass(); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	original, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	var flags windows.SECURITY_INFORMATION = windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	if control&windows.SE_DACL_PROTECTED != 0 {
		flags = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	restore := sync.OnceFunc(func() {
		if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, flags, nil, nil, original, nil); err != nil {
			t.Error(err)
		}
		runtime.KeepAlive(sd)
	})
	t.Cleanup(restore)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	denied, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA,
		AccessMode:        windows.DENY_ACCESS,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid)},
	}}, original)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, denied, nil); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(user)
	return restore
}

// replaceIdentity changes the creation time because NTFS tunneling can reuse the deleted file's timestamp.
func replaceIdentity(t *testing.T, path string, before os.FileInfo) {
	t.Helper()
	if before == nil {
		return
	}
	stat := before.Sys().(*syscall.Win32FileAttributeData)
	setCreationTime(t, path, stat.CreationTime.Nanoseconds()+int64(time.Second))
}

func moveIdentity(t *testing.T, path string, info os.FileInfo) {
	t.Helper()
	setCreationTime(t, path, info.Sys().(*syscall.Win32FileAttributeData).CreationTime.Nanoseconds())
}

func setCreationTime(t *testing.T, path string, at int64) {
	t.Helper()
	created := windows.NsecToFiletime(at)
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := windows.SetFileTime(windows.Handle(file.Fd()), &created, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// DefaultPermissions returns the mode reported for an ordinary writable fixture on this platform.
func DefaultPermissions(mode os.FileMode) os.FileMode {
	if mode&0o111 != 0 {
		return 0o777
	}
	return 0o666
}
