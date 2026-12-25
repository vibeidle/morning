//go:build !darwin

package desktop

import "github.com/egoist/mygo"

func applyLaunchProcessLocale() string { return "" }

func readCFAppleLanguages(bool) []string { return nil }

func saveBundleAppleLanguage(tag string) { mygo.App.SetLocale(tag) }
