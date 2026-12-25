//go:build darwin

package desktop

import (
	"slices"
	"testing"

	"github.com/ebitengine/purego/objc"
)

func TestSetProcessAppleLanguagesIsVolatileOnly(t *testing.T) {
	if !loadProcessLocaleDarwin() {
		t.Fatal("could not load macOS preference APIs")
	}
	ownBefore := readCFAppleLanguages(true)
	globalBefore := readCFAppleLanguages(false)

	pool := processLocaleDarwin.poolPush()
	defer processLocaleDarwin.poolPop(pool)

	nsStringClass := objc.ID(objc.GetClass("NSString"))
	selString := objc.RegisterName("stringWithUTF8String:")
	domainName := nsStringClass.Send(selString, "NSArgumentDomain")
	ud := objc.ID(objc.GetClass("NSUserDefaults")).Send(objc.RegisterName("standardUserDefaults"))
	prevVolatile := ud.Send(objc.RegisterName("volatileDomainForName:"), domainName)
	var savedVolatile objc.ID
	if prevVolatile != 0 {
		savedVolatile = prevVolatile.Send(objc.RegisterName("copy"))
	}
	t.Cleanup(func() {
		cleanupPool := processLocaleDarwin.poolPush()
		defer processLocaleDarwin.poolPop(cleanupPool)
		name := objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), "NSArgumentDomain")
		defaults := objc.ID(objc.GetClass("NSUserDefaults")).Send(objc.RegisterName("standardUserDefaults"))
		if savedVolatile != 0 {
			defaults.Send(objc.RegisterName("setVolatileDomain:forName:"), savedVolatile, name)
			savedVolatile.Send(objc.RegisterName("release"))
		} else {
			defaults.Send(objc.RegisterName("removeVolatileDomainForName:"), name)
		}
	})

	for _, lang := range []string{"en", "zh-Hans"} {
		setProcessAppleLanguages(lang)
		got := cfStringArray(uintptr(ud.Send(objc.RegisterName("arrayForKey:"), nsStringClass.Send(selString, "AppleLanguages"))))
		if !slices.Equal(got, []string{lang}) {
			t.Errorf("NSUserDefaults AppleLanguages = %q, want [%q]", got, lang)
		}
		if ownAfter := readCFAppleLanguages(true); !slices.Equal(ownAfter, ownBefore) {
			t.Errorf("app persistent AppleLanguages changed from %q to %q", ownBefore, ownAfter)
		}
		if globalAfter := readCFAppleLanguages(false); !slices.Equal(globalAfter, globalBefore) {
			t.Errorf("global AppleLanguages changed from %q to %q", globalBefore, globalAfter)
		}
	}
}
