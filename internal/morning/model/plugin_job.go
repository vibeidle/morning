package model

import "time"

type PluginJob struct {
	ID        string    `json:"jobID"`
	Package   string    `json:"package"`
	Argv      []string  `json:"argv"`
	StartedAt time.Time `json:"startedAt"`
	Status    string    `json:"status"`
}
