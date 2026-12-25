//go:build windows

package update

import (
	stderrors "errors"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	pathUser32              = windows.NewLazySystemDLL("user32.dll")
	procSendMessageTimeoutW = pathUser32.NewProc("SendMessageTimeoutW")
)

const (
	hwndBroadcast      uintptr = 0xFFFF
	wmSettingChange    uintptr = 0x001A
	smtoAbortIfHung    uintptr = 0x0002
	envBroadcastTimout uintptr = 5000
)

func addUserPathDir(root registry.Key, keyPath, dir string, broadcast func()) (bool, error) {
	key, _, err := registry.CreateKey(root, keyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return false, err
	}
	defer key.Close()
	current, valType, err := key.GetStringValue("Path")
	if err != nil && !stderrors.Is(err, registry.ErrNotExist) {
		return false, err
	}
	if stderrors.Is(err, registry.ErrNotExist) {
		current = ""
		valType = registry.EXPAND_SZ
	}
	updated, changed := appendPathEntry(current, dir)
	if !changed {
		return false, nil
	}
	if valType == registry.SZ && !strings.Contains(updated, "%") {
		err = key.SetStringValue("Path", updated)
	} else {
		err = key.SetExpandStringValue("Path", updated)
	}
	if err != nil {
		return false, err
	}
	if broadcast != nil {
		broadcast()
	}
	return true, nil
}

func removeUserPathDir(root registry.Key, keyPath, dir string, broadcast func()) error {
	key, err := registry.OpenKey(root, keyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		if stderrors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer key.Close()
	current, valType, err := key.GetStringValue("Path")
	if err != nil {
		if stderrors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	updated, changed := removePathEntry(current, dir)
	if !changed {
		return nil
	}
	if valType == registry.SZ && !strings.Contains(updated, "%") {
		err = key.SetStringValue("Path", updated)
	} else {
		err = key.SetExpandStringValue("Path", updated)
	}
	if err != nil {
		return err
	}
	if broadcast != nil {
		broadcast()
	}
	return nil
}

func broadcastEnvironmentChange() {
	envPtr, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	_, _, _ = procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(envPtr)),
		smtoAbortIfHung,
		envBroadcastTimout,
		uintptr(unsafe.Pointer(&result)),
	)
}
