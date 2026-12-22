package transport

// FixtureEvidence carries named local observations, never a caller-assigned
// score, executable code, credentials or response bodies. HTTP status 0
// means no response was received.
type FixtureEvidence struct {
	Probes    map[string]bool `json:"probes"`
	Status    map[string]int  `json:"status,omitempty"`
	ElapsedMS int64           `json:"elapsed_ms"`
	Turns     int             `json:"turns,omitempty"`
	Tokens    int             `json:"tokens,omitempty"`
	CostUSD   float64         `json:"cost_usd,omitempty"`
}
