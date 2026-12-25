package desktop

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/ebitengine/purego"
)

func desktopSessionAvailable(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, "/bin/launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())).Run() != nil {
		return "no macOS desktop session"
	}
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return "cannot inspect the macOS window server"
	}
	defer purego.Dlclose(cg)
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return "cannot inspect the macOS session"
	}
	defer purego.Dlclose(cf)
	var copySession func() uintptr
	var createString func(uintptr, string, uint32) uintptr
	var getValue func(uintptr, uintptr) uintptr
	var getBool func(uintptr) bool
	var release func(uintptr)
	purego.RegisterLibFunc(&copySession, cg, "CGSessionCopyCurrentDictionary")
	purego.RegisterLibFunc(&createString, cf, "CFStringCreateWithCString")
	purego.RegisterLibFunc(&getValue, cf, "CFDictionaryGetValue")
	purego.RegisterLibFunc(&getBool, cf, "CFBooleanGetValue")
	purego.RegisterLibFunc(&release, cf, "CFRelease")
	session := copySession()
	if session == 0 {
		return "no macOS window server session"
	}
	defer release(session)
	for _, name := range []string{"kCGSSessionOnConsoleKey", "kCGSessionLoginDoneKey"} {
		key := createString(0, name, 0x08000100)
		if key == 0 {
			return "cannot inspect the macOS session"
		}
		value := getValue(session, key)
		release(key)
		if value == 0 || !getBool(value) {
			return "no active macOS desktop session"
		}
	}
	return ""
}
