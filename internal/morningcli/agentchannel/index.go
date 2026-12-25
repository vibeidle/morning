package agentchannel

import (
	"context"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
)

// ReportIndex exposes the scheduler's build through the existing Channel task list.
// A connection loss expires its handle; the next connection receives current progress.
func ReportIndex(ctx context.Context, service *channel.Service, scanner *scan.Scheduler, agentTitle string) {
	title := "Index Agent sessions"
	if agentTitle != "" {
		title = "Index " + agentTitle + " sessions"
	}
	var task *channel.Task
	var epoch time.Time
	ticker := time.NewTicker(channel.TaskReportDelay)
	defer ticker.Stop()
	for {
		connection := service.State()
		if connection.Phase == channel.PhaseOnline {
			if !epoch.Equal(connection.ChangedAt) {
				task = nil
				epoch = connection.ChangedAt
			}
			state, _ := scanner.Status()
			coverage := scanner.Progress()
			progress := &model.TaskProgress{Current: float64(coverage.Indexed), Total: new(float64(coverage.Discovered)), Unit: "sessions"}
			if task == nil {
				var err error
				task, err = service.StartTask(model.Task{ID: "index", Type: "index", Title: title, State: "running", Progress: progress})
				if err != nil {
					task = nil
				}
			}
			if task != nil {
				next := "running"
				if state == scan.StateReady {
					next = "succeeded"
				}
				if err := task.Update(next, progress, ""); err != nil {
					task = nil
				} else if next == "succeeded" {
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
