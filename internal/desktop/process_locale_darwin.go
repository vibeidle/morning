//go:build darwin

package desktop

import (
	"os"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/i18n"
)

const cfStringEncodingUTF8 = 0x08000100

var processLocaleDarwin struct {
	once sync.Once
	ok   bool

	poolPush func() uintptr
	poolPop  func(uintptr)

	cfStringCreateWithCString         func(alloc uintptr, cstr string, encoding uint32) uintptr
	cfStringGetLength                 func(str uintptr) int
	cfStringGetMaximumSizeForEncoding func(length int, encoding uint32) int
	cfStringGetCString                func(str uintptr, buf *byte, bufSize int, encoding uint32) bool
	cfArrayGetCount                   func(arr uintptr) int
	cfArrayGetValueAtIndex            func(arr uintptr, idx int) uintptr
	cfGetTypeID                       func(obj uintptr) uintptr
	cfArrayGetTypeID                  func() uintptr
	cfStringGetTypeID                 func() uintptr
	cfPreferencesCopyValue            func(key, app, user, host uintptr) uintptr
	cfPreferencesSetValue             func(key, value, app, user, host uintptr)
	cfPreferencesSynchronize          func(app, user, host uintptr) bool
	cfRelease                         func(obj uintptr)

	cfAnyApplication     uintptr
	cfCurrentApplication uintptr
	cfCurrentUser        uintptr
	cfAnyHost            uintptr
}

func loadProcessLocaleDarwin() bool {
	processLocaleDarwin.once.Do(func() {
		libObjC, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			return
		}
		libCF, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_GLOBAL|purego.RTLD_NOW); err != nil {
			return
		}
		purego.RegisterLibFunc(&processLocaleDarwin.poolPush, libObjC, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&processLocaleDarwin.poolPop, libObjC, "objc_autoreleasePoolPop")
		purego.RegisterLibFunc(&processLocaleDarwin.cfStringCreateWithCString, libCF, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&processLocaleDarwin.cfStringGetLength, libCF, "CFStringGetLength")
		purego.RegisterLibFunc(&processLocaleDarwin.cfStringGetMaximumSizeForEncoding, libCF, "CFStringGetMaximumSizeForEncoding")
		purego.RegisterLibFunc(&processLocaleDarwin.cfStringGetCString, libCF, "CFStringGetCString")
		purego.RegisterLibFunc(&processLocaleDarwin.cfArrayGetCount, libCF, "CFArrayGetCount")
		purego.RegisterLibFunc(&processLocaleDarwin.cfArrayGetValueAtIndex, libCF, "CFArrayGetValueAtIndex")
		purego.RegisterLibFunc(&processLocaleDarwin.cfGetTypeID, libCF, "CFGetTypeID")
		purego.RegisterLibFunc(&processLocaleDarwin.cfArrayGetTypeID, libCF, "CFArrayGetTypeID")
		purego.RegisterLibFunc(&processLocaleDarwin.cfStringGetTypeID, libCF, "CFStringGetTypeID")
		purego.RegisterLibFunc(&processLocaleDarwin.cfPreferencesCopyValue, libCF, "CFPreferencesCopyValue")
		purego.RegisterLibFunc(&processLocaleDarwin.cfPreferencesSetValue, libCF, "CFPreferencesSetValue")
		purego.RegisterLibFunc(&processLocaleDarwin.cfPreferencesSynchronize, libCF, "CFPreferencesSynchronize")
		purego.RegisterLibFunc(&processLocaleDarwin.cfRelease, libCF, "CFRelease")

		readConst := func(name string) uintptr {
			sym, err := purego.Dlsym(libCF, name)
			if err != nil || sym == 0 {
				return 0
			}
			return **(**uintptr)(unsafe.Pointer(&sym))
		}
		processLocaleDarwin.cfAnyApplication = readConst("kCFPreferencesAnyApplication")
		processLocaleDarwin.cfCurrentApplication = readConst("kCFPreferencesCurrentApplication")
		processLocaleDarwin.cfCurrentUser = readConst("kCFPreferencesCurrentUser")
		processLocaleDarwin.cfAnyHost = readConst("kCFPreferencesAnyHost")
		processLocaleDarwin.ok = processLocaleDarwin.cfAnyApplication != 0 &&
			processLocaleDarwin.cfCurrentApplication != 0 &&
			processLocaleDarwin.cfCurrentUser != 0 &&
			processLocaleDarwin.cfAnyHost != 0
	})
	return processLocaleDarwin.ok
}

func readCFAppleLanguages(own bool) []string {
	if !loadProcessLocaleDarwin() {
		return nil
	}
	app := processLocaleDarwin.cfAnyApplication
	if own {
		app = processLocaleDarwin.cfCurrentApplication
	}
	processLocaleDarwin.cfPreferencesSynchronize(app, processLocaleDarwin.cfCurrentUser, processLocaleDarwin.cfAnyHost)
	key := processLocaleDarwin.cfStringCreateWithCString(0, "AppleLanguages", cfStringEncodingUTF8)
	if key == 0 {
		return nil
	}
	defer processLocaleDarwin.cfRelease(key)
	value := processLocaleDarwin.cfPreferencesCopyValue(key, app, processLocaleDarwin.cfCurrentUser, processLocaleDarwin.cfAnyHost)
	if value == 0 {
		return nil
	}
	defer processLocaleDarwin.cfRelease(value)
	return cfStringArray(value)
}

func cfStringArray(arr uintptr) []string {
	if arr == 0 || processLocaleDarwin.cfGetTypeID(arr) != processLocaleDarwin.cfArrayGetTypeID() {
		return nil
	}
	count := processLocaleDarwin.cfArrayGetCount(arr)
	if count <= 0 {
		return nil
	}
	stringType := processLocaleDarwin.cfStringGetTypeID()
	out := make([]string, 0, count)
	for i := range count {
		item := processLocaleDarwin.cfArrayGetValueAtIndex(arr, i)
		if item == 0 || processLocaleDarwin.cfGetTypeID(item) != stringType {
			continue
		}
		if s := cfStringToGo(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func cfStringToGo(str uintptr) string {
	length := processLocaleDarwin.cfStringGetLength(str)
	if length <= 0 {
		return ""
	}
	maxSize := processLocaleDarwin.cfStringGetMaximumSizeForEncoding(length, cfStringEncodingUTF8) + 1
	if maxSize <= 1 {
		return ""
	}
	buf := make([]byte, maxSize)
	if !processLocaleDarwin.cfStringGetCString(str, &buf[0], maxSize, cfStringEncodingUTF8) {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

// applyLaunchProcessLocale sets AppleLanguages in the current process's
// volatile NSArgumentDomain before AppKit initializes. Because NSArgumentDomain
// lives only in memory for this process, macOS localizes AppKit-added menus
// and Undo/Redo in the app's resolved language without modifying the user's
// global preferences, other apps, or this app's persisted defaults.
func applyLaunchProcessLocale() string {
	if !loadProcessLocaleDarwin() {
		return ""
	}
	locale := launchProcessLocale(os.Getenv("MYGO_LOCALE"), readCFAppleLanguages(true), readCFAppleLanguages(false), i18n.Languages())
	setProcessAppleLanguages(locale)
	return locale
}

func setProcessAppleLanguages(locale string) {
	if locale == "" || !loadProcessLocaleDarwin() {
		return
	}
	pool := processLocaleDarwin.poolPush()
	defer processLocaleDarwin.poolPop(pool)

	nsStringClass := objc.ID(objc.GetClass("NSString"))
	selString := objc.RegisterName("stringWithUTF8String:")
	domainName := nsStringClass.Send(selString, "NSArgumentDomain")
	key := nsStringClass.Send(selString, "AppleLanguages")
	lang := nsStringClass.Send(selString, locale)

	ud := objc.ID(objc.GetClass("NSUserDefaults")).Send(objc.RegisterName("standardUserDefaults"))
	existing := ud.Send(objc.RegisterName("volatileDomainForName:"), domainName)
	var dict objc.ID
	if existing != 0 {
		dict = objc.ID(objc.GetClass("NSMutableDictionary")).Send(objc.RegisterName("dictionaryWithDictionary:"), existing)
	} else {
		dict = objc.ID(objc.GetClass("NSMutableDictionary")).Send(objc.RegisterName("dictionary"))
	}
	langs := objc.ID(objc.GetClass("NSArray")).Send(objc.RegisterName("arrayWithObject:"), lang)
	dict.Send(objc.RegisterName("setObject:forKey:"), langs, key)
	ud.Send(objc.RegisterName("setVolatileDomain:forName:"), dict, domainName)
}

// saveBundleAppleLanguage persists the app's own AppleLanguages preference
// without triggering mygo's live locale relabeling before a restart.
func saveBundleAppleLanguage(tag string) {
	if !loadProcessLocaleDarwin() {
		return
	}
	pool := processLocaleDarwin.poolPush()
	defer processLocaleDarwin.poolPop(pool)

	nsStringClass := objc.ID(objc.GetClass("NSString"))
	selString := objc.RegisterName("stringWithUTF8String:")
	key := nsStringClass.Send(selString, "AppleLanguages")
	var value uintptr
	if tag != "" {
		lang := nsStringClass.Send(selString, tag)
		value = uintptr(objc.ID(objc.GetClass("NSArray")).Send(objc.RegisterName("arrayWithObject:"), lang))
	}
	processLocaleDarwin.cfPreferencesSetValue(
		uintptr(key),
		value,
		processLocaleDarwin.cfCurrentApplication,
		processLocaleDarwin.cfCurrentUser,
		processLocaleDarwin.cfAnyHost,
	)
	processLocaleDarwin.cfPreferencesSynchronize(
		processLocaleDarwin.cfCurrentApplication,
		processLocaleDarwin.cfCurrentUser,
		processLocaleDarwin.cfAnyHost,
	)
}
