package extproto

// ContextMessage is an earlier message from the same source conversation.
// Adapters can attach it when local host history cannot reconstruct a topic.
type ContextMessage struct {
	ID         string `json:"id,omitempty"`
	Sender     string `json:"sender,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	Owner      bool   `json:"owner,omitempty"`
	At         string `json:"at,omitempty"`
	Text       string `json:"text"`
	Scope      string `json:"scope,omitempty"` // "" = primary (topic/chat), "chat" = same-group nearby timeline alongside a topic
}
