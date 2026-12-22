package extproto

import "time"

const (
	CapUsageProvider      = "usage_provider"
	MUsageProviderPublish = "connector.usage_provider.publish"
)

// UsageProvider is one complete snapshot, attributed to the calling extension
// by the host. Clear removes its snapshot. TTLSecs starts at host receipt.
type UsageProvider struct {
	Name           string       `json:"name,omitempty"`
	Plan           string       `json:"plan,omitempty"`
	Status         string       `json:"status,omitempty"`
	Primary        *UsageQuota  `json:"primary,omitempty"`
	Supplemental   []UsageQuota `json:"supplemental,omitempty"`
	Models         []ModelLoad  `json:"models,omitempty"`
	ModelsExpanded bool         `json:"models_expanded,omitempty"`
	UpdatedAt      *time.Time   `json:"updated_at,omitempty"`
	TTLSecs        int          `json:"ttl_s,omitempty"`
	Clear          bool         `json:"clear,omitempty"`
}

type UsageQuota struct {
	Label       string     `json:"label"`
	UsedPercent *float64   `json:"used_percent,omitempty"`
	Used        *float64   `json:"used,omitempty"`
	Total       *float64   `json:"total,omitempty"`
	Unit        string     `json:"unit,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

type ModelLoad struct {
	Name       string     `json:"name"`
	Load       string     `json:"load"` // low | medium | high | unknown
	Multiplier *float64   `json:"multiplier,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}
