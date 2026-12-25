package morning

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
)

// Install through the same validation used by public method installation.
func installAutomationFunction(t *testing.T, app *Service, name, code string, permissions ...string) string {
	t.Helper()
	bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: name, Version: "1.0.0", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermChannelsRead, model.PluginPermChannelsWrite, model.PluginPermLLM}, Description: "Fictional test function " + strings.Join(permissions, " "), Tools: map[string]model.PluginTool{"run": {Script: "run.js", Description: "Run fixture", InputSchema: jsontext.Value(`{"type":"object","additionalProperties":false}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"run.js": []byte(code)}}
	ctx := morningtool.WithAccess(auth.LocalContext(t.Context()), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	if _, err := app.plugins.Install(ctx, bundle, ""); err != nil {
		t.Fatal(err)
	}
	return name + ".run"
}
