package desktop

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/desktop/locales"
	"github.com/vibeidle/morning/internal/morning/model"
)

func sharingMenu(state model.LANSharing) (label string, checked, enabled bool) {
	if state.ReadOnly {
		return locales.TraySharingReason(state.Reason), state.Enabled, false
	}
	if !state.HTTPEnabled {
		return locales.TraySharingUnavailable(), false, false
	}
	return locales.TraySharing(), state.Enabled, true
}

// The tray items' states, kept to label them again when the language changes.
const (
	trayConnecting = iota
	trayReady
	trayUnavailable
)

type trayLabels struct {
	agent, sharing int
	agents         []localAgentState
	sharingState   model.LANSharing
}

func (t trayLabels) agentsLabel() string {
	switch t.agent {
	case trayReady:
		enabledCount, failedCount := 0, 0
		for _, item := range t.agents {
			if item.Enabled {
				enabledCount++
				if item.ProcessState == "failed" {
					failedCount++
				}
			}
		}
		if failedCount > 0 {
			return locales.TrayAgentsFailed(failedCount)
		}
		if enabledCount > 0 {
			return locales.TrayAgentsEnabled(enabledCount)
		}
		return locales.TrayAgentsOff()
	case trayUnavailable:
		return locales.TrayAgentsUnavailable()
	}
	return locales.TrayAgentsConnecting()
}

func (t trayLabels) agentItemState(spec base.LocalAgentSpec) (label string, checked, enabled bool) {
	if t.agent != trayReady {
		return spec.Title, false, false
	}
	for _, item := range t.agents {
		if item.Agent != spec.Agent {
			continue
		}
		if !item.Supported {
			return locales.TrayAgentItem(item.Title, locales.TrayAgentUnsupported()), item.Enabled, false
		}
		if item.Enabled {
			return locales.TrayAgentItem(item.Title, locales.ChProcessState(item.ProcessState)), true, true
		}
		if !item.Available {
			return locales.TrayAgentItem(item.Title, locales.TrayAgentNotDetected()), false, true
		}
		return locales.TrayAgentItem(item.Title, locales.ChProcessState("stopped")), false, true
	}
	return locales.TrayAgentItem(spec.Title, locales.ChProcessState("stopped")), false, false
}

func (t trayLabels) sharingLabel() string {
	switch t.sharing {
	case trayReady:
		label, _, _ := sharingMenu(t.sharingState)
		return label
	case trayUnavailable:
		return locales.TraySharingUnavailable()
	}
	return locales.TraySharingConnecting()
}

// finishTrayOperation distinguishes a rejected change from a lost connection.
func finishTrayOperation(err error, report func(error), refresh func() error) error {
	if err != nil {
		report(err)
	}
	return refresh()
}
