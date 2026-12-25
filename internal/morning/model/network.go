package model

// LANSharing describes the effective HTTP gateway exposure, port, and console address.
type LANSharing struct {
	Enabled           bool     `json:"enabled"`
	HTTPEnabled       bool     `json:"httpEnabled"`
	CanToggleHTTP     bool     `json:"canToggleHTTP"`
	Port              int      `json:"port"`
	ReadOnly          bool     `json:"readOnly"`
	Reason            string   `json:"reason,omitempty"`
	PublicURL         string   `json:"publicURL"`
	PublicURLExplicit bool     `json:"publicURLExplicit"`
	LANURLs           []string `json:"lanURLs,omitempty"`
}

// NetworkPatch carries optional partial updates to the HTTP gateway configuration.
type NetworkPatch struct {
	Enabled     *bool
	HTTPEnabled *bool
	Port        *int
}
