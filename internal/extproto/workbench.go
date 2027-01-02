package extproto

import "time"

const (
	MWorkbenchRender = "workbench.render"
	MWorkbenchRead   = "workbench.read"
	MWorkbenchAction = "workbench.action"

	WorkbenchVersion    = 1
	WorkbenchMaxView    = 64 << 10
	WorkbenchMaxRows    = 80
	WorkbenchMaxTrend   = 32
	WorkbenchMaxSummary = 500 // Unicode characters

	WorkbenchReadingDailyElectricity = "daily_electricity"
)

type WorkbenchViewRequest struct {
	View string `json:"view"`
}

type WorkbenchView struct {
	Version   int                `json:"version"`
	Status    string             `json:"status,omitempty"`
	Summary   string             `json:"summary,omitempty"` // plain text
	UpdatedAt time.Time          `json:"updated_at,omitzero"`
	TimeZone  string             `json:"time_zone,omitempty"` // IANA time zone reported by the source (e.g. "Asia/Singapore")
	Sections  []WorkbenchSection `json:"sections"`
}

type WorkbenchSection struct {
	Title string         `json:"title"`
	Rows  []WorkbenchRow `json:"rows"`
}

type WorkbenchRow struct {
	Kind     string           `json:"kind"`               // text | metric
	ID       string           `json:"id,omitempty"`       // source-assigned reading/entity identity
	Reading  string           `json:"reading,omitempty"`  // semantic reading kind (e.g. "daily_electricity")
	TimeZone string           `json:"time_zone,omitempty"` // IANA time zone for this reading (overrides view.TimeZone)
	Label    string           `json:"label"`
	Value    string           `json:"value,omitempty"`
	Detail   string           `json:"detail,omitempty"`
	Tone     string           `json:"tone,omitempty"` // ok | warn | bad
	Trend    []float64        `json:"trend,omitempty"`
	Action   *WorkbenchButton `json:"action,omitempty"`
}

type WorkbenchButton struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Disabled bool   `json:"disabled,omitempty"`
}

type WorkbenchReadRequest struct {
	WorkbenchViewRequest
	Purpose string `json:"purpose"` // agent | human | snapshot
}

type WorkbenchRead struct {
	Markdown string    `json:"markdown"`
	DataAt   time.Time `json:"data_at,omitzero"`
}

// WorkbenchActionRequest binds execution to the state seen at preparation.
// The extension must check Expected against current state before a write and
// deduplicate executions by OperationID, including when a reply is lost.
type WorkbenchActionRequest struct {
	WorkbenchViewRequest
	Phase       string `json:"phase"` // prepare | execute
	Action      string `json:"action"`
	OperationID string `json:"operation_id"`
	Expected    string `json:"expected,omitempty"`
}

type WorkbenchPreview struct {
	Title    string `json:"title"`
	Detail   string `json:"detail"`   // target, current state, intended result and effects
	Expected string `json:"expected"` // opaque state revision, kept on the hub
}

type WorkbenchActionResult struct {
	Message string `json:"message"` // observed outcome after a state readback
}
