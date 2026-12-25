package desktop

import (
	_ "embed"

	"github.com/egoist/mygo"
)

// trayIconPNG is the 32x32 Retina monochrome template mark for the desktop menu bar.
//
//go:embed assets/tray-template.png
var trayIconPNG []byte

// trayOptions builds the desktop tray configuration with the embedded template icon.
func trayOptions(menu *mygo.Menu) mygo.TrayOptions {
	return mygo.TrayOptions{
		ID:             "morning",
		Icon:           trayIconPNG,
		IconIsTemplate: true,
		ToolTip:        "morning",
		Menu:           menu,
	}
}
