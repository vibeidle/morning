//go:build windows

package update

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestCreateShortcutRealCOM(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	targetDir := filepath.Join(root, "测试 目录")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}
	targetExe := filepath.Join(targetDir, "morning.exe")
	if err := os.WriteFile(targetExe, []byte("synthetic"), 0755); err != nil {
		t.Fatal(err)
	}
	lnkPath := filepath.Join(root, "Start Menu", "morning.lnk")
	if err := createStartMenuShortcut(lnkPath, targetExe); err != nil {
		t.Fatalf("createStartMenuShortcut failed: %v", err)
	}

	gotPath, gotWorkDir, gotIconPath, gotIconIndex := readShortcutViaCOM(t, lnkPath)
	if !strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(targetExe)) {
		t.Fatalf("shortcut target = %q, want %q", gotPath, targetExe)
	}
	if !strings.EqualFold(filepath.Clean(gotWorkDir), filepath.Clean(targetDir)) {
		t.Fatalf("shortcut working dir = %q, want %q", gotWorkDir, targetDir)
	}
	if !strings.EqualFold(filepath.Clean(gotIconPath), filepath.Clean(targetExe)) || gotIconIndex != 0 {
		t.Fatalf("shortcut icon = (%q, %d), want (%q, 0)", gotIconPath, gotIconIndex, targetExe)
	}
}

func readShortcutViaCOM(t *testing.T, lnkPath string) (string, string, string, int32) {
	t.Helper()
	hrRaw, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	hr := uint32(hrRaw)
	switch hr {
	case sOK, sFalse:
		defer procCoUninitialize.Call()
	case rpcEChangedMode:
	default:
		t.Fatalf("CoInitializeEx failed: 0x%08x", hr)
	}

	var shellLink *comInterface
	hrRaw, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&shellLink)),
	)
	if uint32(hrRaw) != sOK || shellLink == nil {
		t.Fatalf("CoCreateInstance(IShellLinkW) failed: 0x%08x", uint32(hrRaw))
	}
	defer func() {
		_, _, _ = syscall.SyscallN(shellLink.vtbl[2], uintptr(unsafe.Pointer(shellLink)))
	}()

	var persistFile *comInterface
	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[0],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&iidIPersistFile)),
		uintptr(unsafe.Pointer(&persistFile)),
	)
	if uint32(hrRaw) != sOK || persistFile == nil {
		t.Fatalf("QueryInterface(IPersistFile) failed: 0x%08x", uint32(hrRaw))
	}
	defer func() {
		_, _, _ = syscall.SyscallN(persistFile.vtbl[2], uintptr(unsafe.Pointer(persistFile)))
	}()

	lnkPtr, err := windows.UTF16PtrFromString(lnkPath)
	if err != nil {
		t.Fatal(err)
	}
	hrRaw, _, _ = syscall.SyscallN(
		persistFile.vtbl[5],
		uintptr(unsafe.Pointer(persistFile)),
		uintptr(unsafe.Pointer(lnkPtr)),
		0,
	)
	runtime.KeepAlive(lnkPtr)
	if uint32(hrRaw) != sOK {
		t.Fatalf("IPersistFile.Load failed: 0x%08x", uint32(hrRaw))
	}

	pathBuf := make([]uint16, 1024)
	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[3],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&pathBuf[0])),
		uintptr(len(pathBuf)),
		0,
		0,
	)
	runtime.KeepAlive(pathBuf)
	if uint32(hrRaw) != sOK {
		t.Fatalf("IShellLinkW.GetPath failed: 0x%08x", uint32(hrRaw))
	}

	dirBuf := make([]uint16, 1024)
	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[8],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&dirBuf[0])),
		uintptr(len(dirBuf)),
	)
	runtime.KeepAlive(dirBuf)
	if uint32(hrRaw) != sOK {
		t.Fatalf("IShellLinkW.GetWorkingDirectory failed: 0x%08x", uint32(hrRaw))
	}

	iconBuf := make([]uint16, 1024)
	var iconIndex int32
	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[16],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&iconBuf[0])),
		uintptr(len(iconBuf)),
		uintptr(unsafe.Pointer(&iconIndex)),
	)
	runtime.KeepAlive(iconBuf)
	if uint32(hrRaw) != sOK {
		t.Fatalf("IShellLinkW.GetIconLocation failed: 0x%08x", uint32(hrRaw))
	}
	return windows.UTF16ToString(pathBuf), windows.UTF16ToString(dirBuf), windows.UTF16ToString(iconBuf), iconIndex
}
