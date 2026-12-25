package desktop

import "context"

func desktopSessionAvailable(context.Context) string {
	return "this app supports macOS and Windows only"
}
