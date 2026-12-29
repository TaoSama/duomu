package duomu

import (
	"errors"
	"strings"
	"time"
)

// kbDerivedLinkRelation records the explicit lineage from a promoted derived
// object back to the raw material it was curated from.
const kbDerivedLinkRelation = "derived_from"

// kbPromotableDerivedKinds is the set of object kinds a human can derive from
// archived raw material through an explicit promotion.
var kbPromotableDerivedKinds = map[string]bool{
	kbKindProject: true,
	kbKindTopic:   true,
	kbKindPerson:  true,
}

// kbDerivedObjectPath resolves the materialization path for a promoted object.
func kbDerivedObjectPath(kind, id string) (string, error) {
	switch kind {
	case kbKindProject:
		return "projects/" + id + "/profile.md", nil
	case kbKindTopic:
		return "topics/" + id + ".md", nil
	case kbKindPerson:
		return "people/" + id + ".md", nil
	default:
		return "", errors.New("unsupported derived kind")
	}
}

// promoteObject creates a derived project/topic/person object from an existing
// forced-private raw chat or doc object through an explicit human action. It
// is the production path that connects real ingestion (including workbench
// document archival) to the sanitized public index: the promoted object starts
// private and the human exposes it through setPrivate, which writes kb_public.
// The raw material stays in place and stays private.
func (c *kbCorrect) promoteObject(rawID, derivedKind, title string) (*kbObject, error) {
	if !kbPromotableDerivedKinds[derivedKind] {
		return nil, errors.New("derived kind must be one of project, topic, person")
	}
	store := &kbObjectStore{db: c.db}
	raw, err := store.getVisible(rawID)
	if err != nil {
		return nil, err
	}
	if !kbRawKinds[raw.Kind] {
		return nil, errors.New("only raw chat or doc material can be promoted")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = raw.Title
	}
	if title == "" {
		return nil, errors.New("promoted object requires a title")
	}
	id := kbSafeID(derivedKind + "-" + randomToken()[:20])
	path, err := kbDerivedObjectPath(derivedKind, id)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	derived := &kbObject{
		ID: id, Kind: derivedKind, Path: path, Title: clip(title, 120),
		Status: kbObjectActive, Private: true, LastSeenAt: now, UpdatedAt: now,
		InputHash: raw.InputHash,
	}

	tx, err := c.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := kbVisibleObject(tx, rawID)
	if err != nil {
		return nil, err
	}
	if current.Kind != raw.Kind || current.InputHash != raw.InputHash || current.Title != raw.Title {
		return nil, errKBGenerationIneligible
	}
	if err := store.upsertTx(tx, derived); err != nil {
		return nil, err
	}
	// Carry the real provenance chain onto the derived object so its sources
	// remain traceable after promotion.
	provRows, err := tx.Query(`SELECT source,ref,locator FROM kb_provenance WHERE object_id=?`, rawID)
	if err != nil {
		return nil, err
	}
	type provKey struct{ source, ref, locator string }
	var provs []provKey
	for provRows.Next() {
		var k provKey
		if err := provRows.Scan(&k.source, &k.ref, &k.locator); err != nil {
			provRows.Close()
			return nil, err
		}
		provs = append(provs, k)
	}
	provRows.Close()
	if err := provRows.Err(); err != nil {
		return nil, err
	}
	for _, k := range provs {
		if err := store.addProvenanceTx(tx, id, k.source, k.ref, k.locator, now); err != nil {
			return nil, err
		}
	}
	// Explicit lineage edge, written in the same transaction.
	if _, err := tx.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(from_id,to_id,relation) DO UPDATE SET state=excluded.state,updated_at=excluded.updated_at`,
		id, rawID, kbDerivedLinkRelation, kbLinkActive, kbWriterUser, "", now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return derived, nil
}

// kbPromoteInput is the wire payload for the promotion endpoint.
type kbPromoteInput struct {
	ObjectID string `json:"object_id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
}
