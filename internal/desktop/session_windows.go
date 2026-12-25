package desktop

import (
	"context"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	sessionUser32                 = windows.NewLazySystemDLL("user32.dll")
	procGetProcessWindowStation   = sessionUser32.NewProc("GetProcessWindowStation")
	procGetUserObjectInformationW = sessionUser32.NewProc("GetUserObjectInformationW")
)

const uoiFlags = 1

type userObjectFlags struct {
	inherit  int32
	reserved int32
	flags    uint32
}

func desktopSessionAvailable(context.Context) string {
	station, _, _ := procGetProcessWindowStation.Call()
	if station == 0 {
		return "no interactive desktop session"
	}
	var info userObjectFlags
	var needed uint32
	ok, _, _ := procGetUserObjectInformationW.Call(
		station,
		uoiFlags,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&needed)),
	)
	if ok == 0 || !windowStationVisible(info.flags) {
		return "no interactive desktop session"
	}
	return ""
}
