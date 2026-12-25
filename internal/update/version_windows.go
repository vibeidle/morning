//go:build windows

package update

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	versionDLL                 = windows.NewLazySystemDLL("version.dll")
	procGetFileVersionInfoSize = versionDLL.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfo     = versionDLL.NewProc("GetFileVersionInfoW")
	procVerQueryValue          = versionDLL.NewProc("VerQueryValueW")
)

const vsFixedFileInfoSignature uint32 = 0xFEEF04BD

func readExecutableVersion(path string) string {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var handle uint32
	size, _, _ := procGetFileVersionInfoSize.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&handle)),
	)
	if size == 0 {
		return ""
	}
	buf := make([]byte, size)
	ok, _, _ := procGetFileVersionInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		size,
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if ok == 0 {
		runtime.KeepAlive(buf)
		return ""
	}
	if prodVer := queryVersionString(buf, `\StringFileInfo\040904b0\ProductVersion`); prodVer != "" {
		runtime.KeepAlive(buf)
		return prodVer
	}
	fixedVer := queryFixedFileVersion(buf)
	runtime.KeepAlive(buf)
	return fixedVer
}

func queryVersionString(buf []byte, subBlock string) string {
	blockPtr, err := windows.UTF16PtrFromString(subBlock)
	if err != nil {
		return ""
	}
	var valPtr *uint16
	var valLen uint32
	ok, _, _ := procVerQueryValue.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(blockPtr)),
		uintptr(unsafe.Pointer(&valPtr)),
		uintptr(unsafe.Pointer(&valLen)),
	)
	if ok == 0 || valPtr == nil || valLen == 0 {
		return ""
	}
	raw := windows.UTF16PtrToString(valPtr)
	return strings.TrimSpace(raw)
}

func queryFixedFileVersion(buf []byte) string {
	blockPtr, err := windows.UTF16PtrFromString(`\`)
	if err != nil {
		return ""
	}
	var valPtr *byte
	var valLen uint32
	ok, _, _ := procVerQueryValue.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(blockPtr)),
		uintptr(unsafe.Pointer(&valPtr)),
		uintptr(unsafe.Pointer(&valLen)),
	)
	if ok == 0 || valPtr == nil || valLen < 16 {
		return ""
	}
	fixed := unsafe.Slice(valPtr, 16)
	sig := binary.LittleEndian.Uint32(fixed[0:4])
	if sig != vsFixedFileInfoSignature {
		return ""
	}
	ms := binary.LittleEndian.Uint32(fixed[8:12])
	ls := binary.LittleEndian.Uint32(fixed[12:16])
	major := ms >> 16
	minor := ms & 0xffff
	patch := ls >> 16
	if major == 0 && minor == 0 && patch == 0 {
		return ""
	}
	return fmt.Sprintf("v%d.%d.%d", major, minor, patch)
}
