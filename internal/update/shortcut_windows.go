//go:build windows

package update

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shortcutOle32        = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx   = shortcutOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = shortcutOle32.NewProc("CoUninitialize")
	procCoCreateInstance = shortcutOle32.NewProc("CoCreateInstance")
)

const (
	coinitApartmentThreaded uintptr = 0x2
	clsctxInprocServer      uintptr = 0x1
	sOK                     uint32  = 0x00000000
	sFalse                  uint32  = 0x00000001
	rpcEChangedMode         uint32  = 0x80010106
)

var (
	clsidShellLink = windows.GUID{
		Data1: 0x00021401,
		Data2: 0x0000,
		Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIShellLinkW = windows.GUID{
		Data1: 0x000214F9,
		Data2: 0x0000,
		Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIPersistFile = windows.GUID{
		Data1: 0x0000010B,
		Data2: 0x0000,
		Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
)

type comVtbl [24]uintptr

type comInterface struct {
	vtbl *comVtbl
}

func createStartMenuShortcut(lnkPath, targetExe string) error {
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0755); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hrRaw, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	hr := uint32(hrRaw)
	switch hr {
	case sOK, sFalse:
		defer procCoUninitialize.Call()
	case rpcEChangedMode:
	default:
		return fmt.Errorf("CoInitializeEx failed: 0x%08x", hr)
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
		return fmt.Errorf("CoCreateInstance(IShellLinkW) failed: 0x%08x", uint32(hrRaw))
	}
	defer func() {
		_, _, _ = syscall.SyscallN(shellLink.vtbl[2], uintptr(unsafe.Pointer(shellLink)))
	}()

	targetPtr, err := windows.UTF16PtrFromString(targetExe)
	if err != nil {
		return err
	}
	workDirPtr, err := windows.UTF16PtrFromString(filepath.Dir(targetExe))
	if err != nil {
		return err
	}
	descPtr, err := windows.UTF16PtrFromString("morning")
	if err != nil {
		return err
	}
	lnkPtr, err := windows.UTF16PtrFromString(lnkPath)
	if err != nil {
		return err
	}

	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[20],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(targetPtr)),
	)
	runtime.KeepAlive(targetPtr)
	if uint32(hrRaw) != sOK {
		return fmt.Errorf("IShellLinkW.SetPath failed: 0x%08x", uint32(hrRaw))
	}

	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[9],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(workDirPtr)),
	)
	runtime.KeepAlive(workDirPtr)
	if uint32(hrRaw) != sOK {
		return fmt.Errorf("IShellLinkW.SetWorkingDirectory failed: 0x%08x", uint32(hrRaw))
	}

	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[7],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(descPtr)),
	)
	runtime.KeepAlive(descPtr)
	if uint32(hrRaw) != sOK {
		return fmt.Errorf("IShellLinkW.SetDescription failed: 0x%08x", uint32(hrRaw))
	}

	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[17],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(targetPtr)),
		0,
	)
	runtime.KeepAlive(targetPtr)
	if uint32(hrRaw) != sOK {
		return fmt.Errorf("IShellLinkW.SetIconLocation failed: 0x%08x", uint32(hrRaw))
	}

	var persistFile *comInterface
	hrRaw, _, _ = syscall.SyscallN(
		shellLink.vtbl[0],
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&iidIPersistFile)),
		uintptr(unsafe.Pointer(&persistFile)),
	)
	if uint32(hrRaw) != sOK || persistFile == nil {
		return fmt.Errorf("QueryInterface(IPersistFile) failed: 0x%08x", uint32(hrRaw))
	}
	defer func() {
		_, _, _ = syscall.SyscallN(persistFile.vtbl[2], uintptr(unsafe.Pointer(persistFile)))
	}()

	hrRaw, _, _ = syscall.SyscallN(
		persistFile.vtbl[6],
		uintptr(unsafe.Pointer(persistFile)),
		uintptr(unsafe.Pointer(lnkPtr)),
		1,
	)
	runtime.KeepAlive(lnkPtr)
	if uint32(hrRaw) != sOK {
		return fmt.Errorf("IPersistFile.Save failed: 0x%08x", uint32(hrRaw))
	}
	return nil
}
