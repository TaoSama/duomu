package duomu

import "errors"

// Lifecycle states for the knowledge-base experiment.
const (
	kbStatusOff      = "off"
	kbStatusStarting = "starting"
	kbStatusOn       = "on"
	kbStatusError    = "error"
	kbStatusStopping = "stopping"
)

// Object kinds. Raw kinds hold original material and are always private;
// derived kinds may be exposed through the sanitized public index.
const (
	kbKindProject = "project"
	kbKindTopic   = "topic"
	kbKindChat    = "chat"
	kbKindPerson  = "person"
	kbKindDoc     = "doc"
)

// All raw-material kinds are forced private regardless of stored flags.
var kbRawKinds = map[string]bool{kbKindChat: true, kbKindDoc: true}

// Search document kinds share one scope; kb_public is the sanitized set.
const (
	searchKindKB       = "kb"
	searchKindKBPublic = "kb_public"
	searchScopeKB      = "kb"
)

// Object status values.
const (
	kbObjectActive  = "active"
	kbObjectFading  = "fading"
	kbObjectTrashed = "trashed"
)

// Retention and collection defaults.
const (
	kbDefaultTextDays       = 365
	kbDefaultAttachmentDays = 30
	kbFadeDays              = 60
	kbMineContextDefault    = 50
	kbMineContextMax        = 200
	kbRetentionDaysMax      = 36500
)

// Bounded storage and query limits; named here so tests can lock the contract.
const (
	kbSearchDefaultLimit = 40
	kbFolderMaxEntries   = 200
	kbFolderReadBytes    = 64 << 10
	// kbArchiveDocMaxBytes bounds a document archived into the KB itself; it is
	// deliberately larger than the model prompt cap so archiving never drops a
	// document's tail. kbJobInputMaxBytes (24 KiB) only bounds model inputs.
	kbArchiveDocMaxBytes = 256 << 10
)

// Writer precedence for the same field.
const (
	kbWriterUser      = "user"
	kbWriterExtension = "extension"
	kbWriterPipeline  = "pipeline"
)

// Link relations and states.
const (
	kbLinkActive   = "active"
	kbLinkExcluded = "excluded"
)

var (
	errKBOff              = errors.New("knowledge-base is switched off")
	errKBReadOnly         = errors.New("knowledge-base is open read-only")
	errKBRevisionConflict = errors.New("knowledge-base revision conflict")
	errKBUnknownField     = errors.New("knowledge-base field is not editable")
	errKBSettingsConflict = errors.New("knowledge-base settings were updated concurrently")
	errKBRulesConflict    = errors.New("knowledge-base rules were updated concurrently")
)
