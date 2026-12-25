package desktop

import (
	"encoding/json/v2"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

type webProbeLabels struct {
	SystemTitle, BrowserAccess, AddressUnavailable                          string
	OpenLogFolder, Copy, Copied, OpenInBrowser, Settings, Library           string
	Language, ChangeLanguage                                                string
	RowMenu, FullPage, Saved, Saving, KeepEditing, Discard                  string
	ChooseFiles, AttachFile, CancelUpload, DropFolderRefused, PasteTooLarge string
	SendAssistant, SendChat                                                 string
}

func loadWebProbeLabels(t *testing.T, locale string) webProbeLabels {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate Web probe labels source")
	}
	script := filepath.Join(filepath.Dir(source), "../../web/testdata/desktop-probe-labels.mjs")
	output, err := exec.CommandContext(t.Context(), "node", script, locale).Output()
	if err != nil {
		t.Fatalf("read Web catalogs for %s: %v", locale, err)
	}
	var labels webProbeLabels
	if err := json.Unmarshal(output, &labels); err != nil {
		t.Fatal(err)
	}
	return labels
}

func webProbeFindText(selector, label string) string {
	return fmt.Sprintf(`[...document.querySelectorAll(%q)].find(node => node.textContent.trim() === %q)`, selector, label)
}

func webProbeByLabel(selector, label string) string {
	return fmt.Sprintf(`document.querySelector(%q)`, fmt.Sprintf(`%s[aria-label=%q]`, selector, label))
}
