package duomu

// A topic can contribute several files, and a file can be referenced by
// several topics. Both incremental writers must consider every source in
// the connected set before choosing the most recent route for each file.
type searchEntryFiles map[*Entry][]searchDoc

func (sources searchEntryFiles) expand(topics, files map[string]bool) {
	if len(topics) == 0 && len(files) == 0 {
		return
	}
	for {
		prevTopics, prevFiles := len(topics), len(files)
		for e, docs := range sources {
			key := topicKey(e.Topic)
			if !topics[key] && !sharesSearchFile(docs, files) {
				continue
			}
			if key != "" {
				topics[key] = true
			}
			for _, d := range docs {
				files[d.DocID] = true
			}
		}
		if len(topics) == prevTopics && len(files) == prevFiles {
			return
		}
	}
}

func sharesSearchFile(docs []searchDoc, files map[string]bool) bool {
	for _, d := range docs {
		if files[d.DocID] {
			return true
		}
	}
	return false
}

// Restrict the snapshot to files that need refreshing. Keep the real
// hashes for comparison so unchanged winners need no SQLite write.
func (sources searchEntryFiles) retainPending(existing map[string]string) {
	topics, files := map[string]bool{}, map[string]bool{}
	for e, docs := range sources {
		for _, d := range docs {
			if existing["entry:"+e.ID] == "" || existing[d.DocID] == "" {
				files[d.DocID] = true
			}
		}
	}
	sources.expand(topics, files)
	for e, docs := range sources {
		if !sharesSearchFile(docs, files) {
			delete(sources, e)
		}
	}
}

// A clean working set can reuse immutable projections from the last save.
// Parse any unsaved entries outside sp.mu.
func (snap *searchStateSnapshot) collectEntryFiles(saved stateSaveVersions) {
	snap.files = searchEntryFiles{}
	for i := range snap.entries {
		e := &snap.entries[i]
		if !searchEntryIndexable(e) {
			continue
		}
		row, ok := saved.rows[stateRowKey{"entries", e.ID}]
		files := row.files
		if snap.dirty || !ok {
			files = searchDocsForEntryFiles(e)
		}
		if len(files) > 0 {
			snap.files[e] = files
		}
	}
}
