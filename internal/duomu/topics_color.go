package duomu

import (
	"cmp"
	"log"
	"slices"
	"time"
)

// topicChroma holds approximate CIELAB (a*, b*) coordinates for palette slots
// 1..topicColors (--topic-1..12), used to maximize perceptual separation when
// picking a color for a newly appearing topic.
var topicChroma = [topicColors][2]int{
	{24, -66},  // 1: cobalt blue
	{44, -69},  // 2: indigo
	{62, -52},  // 3: violet / orchid
	{66, -3},   // 4: magenta / berry
	{60, 31},   // 5: crimson / rose
	{45, 52},   // 6: terracotta / rust
	{14, 54},   // 7: amber / ochre
	{-25, 49},  // 8: olive / moss
	{-45, 31},  // 9: emerald / forest
	{-33, -1},  // 10: teal / jade
	{-6, -37},  // 11: cerulean / sky
	{16, 24},   // 12: warm sienna / bronze
}

func validTopicColor(c int) bool {
	return c >= 1 && c <= topicColors
}

func topicColorDist2(a, b int) int {
	if !validTopicColor(a) || !validTopicColor(b) {
		return 0
	}
	da := topicChroma[a-1][0] - topicChroma[b-1][0]
	db := topicChroma[a-1][1] - topicChroma[b-1][1]
	return da*da + db*db
}

func topicColorRingDist(a, b int) int {
	d := (a - b + topicColors) % topicColors
	if rev := topicColors - d; rev < d {
		return rev
	}
	return d
}

// pickTopicColor selects a 1..topicColors slot for a topic on first appearance.
// It strictly avoids colors already used by active topics whenever an unused
// slot exists, maximizes perceptual Lab distance from active/adjacent colors,
// and gracefully wraps around to the least-used, farthest-from-neighbors slot
// when active topics exceed topicColors.
func pickTopicColor(name string, activeOrder, visibleOrder []int) int {
	pref := topicColor(name)

	var activeCount [topicColors + 1]int
	activeClean := make([]int, 0, len(activeOrder))
	for _, c := range activeOrder {
		if validTopicColor(c) {
			activeCount[c]++
			activeClean = append(activeClean, c)
		}
	}
	var visibleCount [topicColors + 1]int
	visibleClean := make([]int, 0, len(visibleOrder))
	for _, c := range visibleOrder {
		if validTopicColor(c) {
			visibleCount[c]++
			visibleClean = append(visibleClean, c)
		}
	}

	refOrder := activeClean
	refCount := &activeCount
	if len(refOrder) == 0 {
		refOrder = visibleClean
		refCount = &visibleCount
	}
	if len(refOrder) == 0 {
		return pref
	}

	minCount := refCount[1]
	for c := 2; c <= topicColors; c++ {
		if refCount[c] < minCount {
			minCount = refCount[c]
		}
	}
	pool := make([]int, 0, topicColors)
	for c := 1; c <= topicColors; c++ {
		if refCount[c] == minCount {
			pool = append(pool, c)
		}
	}
	if len(pool) == 1 {
		return pool[0]
	}

	// When unused slots exist (minCount == 0), maximize distance from all reference
	// colors. When wrapping around (minCount > 0), avoid the most recent/adjacent
	// reference colors while leaving candidates in pool to compare.
	avoid := refOrder
	if minCount > 0 {
		const maxWrapAvoid = 6
		limit := min(len(pool)-1, maxWrapAvoid)
		inPool := [topicColors + 1]bool{}
		for _, c := range pool {
			inPool[c] = true
		}
		seen := [topicColors + 1]bool{}
		seenCount := 0
		avoid = make([]int, 0, len(refOrder))
		for _, c := range refOrder {
			if inPool[c] && !seen[c] {
				if seenCount >= limit {
					break
				}
				seen[c] = true
				seenCount++
			}
			avoid = append(avoid, c)
		}
	}

	type score struct {
		minRefDist int
		negVisCnt  int
		minVisDist int
		negPrefD   int
		negColor   int
	}
	better := func(a, b score) bool {
		if a.minRefDist != b.minRefDist {
			return a.minRefDist > b.minRefDist
		}
		if a.negVisCnt != b.negVisCnt {
			return a.negVisCnt > b.negVisCnt
		}
		if a.minVisDist != b.minVisDist {
			return a.minVisDist > b.minVisDist
		}
		if a.negPrefD != b.negPrefD {
			return a.negPrefD > b.negPrefD
		}
		return a.negColor > b.negColor
	}

	bestColor := pool[0]
	var bestScore score
	for idx, c := range pool {
		minRefD := 1 << 30
		for _, u := range avoid {
			if d := topicColorDist2(c, u); d < minRefD {
				minRefD = d
			}
		}
		if len(avoid) == 0 {
			minRefD = 0
		}
		minVisD := 0
		if len(visibleClean) > 0 {
			minVisD = 1 << 30
			for _, u := range visibleClean {
				if d := topicColorDist2(c, u); d < minVisD {
					minVisD = d
				}
			}
		}
		sc := score{
			minRefDist: minRefD,
			negVisCnt:  -visibleCount[c],
			minVisDist: minVisD,
			negPrefD:   -topicColorRingDist(c, pref),
			negColor:   -c,
		}
		if idx == 0 || better(sc, bestScore) {
			bestScore = sc
			bestColor = c
		}
	}
	return bestColor
}

func (sp *Super) loadTopicColors() error {
	if sp.db == nil {
		return nil
	}
	rows, err := sp.db.Query(`SELECT topic, color FROM topic_colors`)
	if err != nil {
		return err
	}
	defer rows.Close()
	loaded := map[string]int{}
	for rows.Next() {
		var name string
		var color int
		if err := rows.Scan(&name, &color); err != nil {
			return err
		}
		if name != "" && validTopicColor(color) {
			loaded[name] = color
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sp.topicColors = loaded
	return nil
}

func (sp *Super) persistTopicColorsLocked(pairs map[string]int) {
	if len(pairs) == 0 {
		return
	}
	if sp.db == nil {
		return
	}
	now := time.Now().Unix()
	tx, err := sp.db.Begin()
	if err != nil {
		log.Printf("persist topic colors: %v", err)
		sp.queuePendingTopicColorsLocked(pairs)
		return
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO topic_colors(topic, color, created_at) VALUES(?, ?, ?)
		ON CONFLICT(topic) DO UPDATE SET color = excluded.color`)
	if err != nil {
		log.Printf("prepare topic colors: %v", err)
		sp.queuePendingTopicColorsLocked(pairs)
		return
	}
	defer stmt.Close()
	for name, color := range pairs {
		if name == "" || !validTopicColor(color) {
			continue
		}
		if _, err := stmt.Exec(name, color, now); err != nil {
			log.Printf("save topic color %q: %v", name, err)
			sp.queuePendingTopicColorsLocked(pairs)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("commit topic colors: %v", err)
		sp.queuePendingTopicColorsLocked(pairs)
		return
	}
	for name := range pairs {
		delete(sp.topicColorsPending, name)
	}
}

func (sp *Super) queuePendingTopicColorsLocked(pairs map[string]int) {
	if sp.topicColorsPending == nil {
		sp.topicColorsPending = map[string]int{}
	}
	for name, color := range pairs {
		if name != "" && validTopicColor(color) {
			sp.topicColorsPending[name] = color
		}
	}
}

func (sp *Super) flushPendingTopicColorsLocked() {
	if len(sp.topicColorsPending) == 0 || sp.db == nil {
		return
	}
	batch := make(map[string]int, len(sp.topicColorsPending))
	for name, color := range sp.topicColorsPending {
		batch[name] = color
	}
	sp.persistTopicColorsLocked(batch)
}

func (sp *Super) topicHasRunningWorkerLocked(topic string) bool {
	if topic == "" {
		return false
	}
	for _, w := range sp.st.Workers {
		if w != nil && w.Topic == topic && workerRunning(w) {
			return true
		}
	}
	return false
}

// ensureTopicColorLocked returns a topic's persisted color, or assigns and
// persists a collision-avoiding color on first appearance. When active is true
// and an existing persisted color collides with another currently active topic
// while an unused active slot exists, it reassigns and persists a free slot.
func (sp *Super) ensureTopicColorLocked(name string, active bool) int {
	name = cleanTopic(name)
	if name == "" {
		return 1
	}
	if sp.topicColors == nil {
		sp.topicColors = map[string]int{}
	}
	existing, hasExisting := sp.topicColors[name]
	if hasExisting && validTopicColor(existing) && !active {
		return existing
	}

	now := time.Now()
	seenActive := map[string]bool{name: true}
	var activeOrder []int
	// 1. Waiting pending topics (newest first).
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e == nil || e.Removed || !isMainThread(e.Thread) || e.Topic == "" || seenActive[e.Topic] {
			continue
		}
		if sp.waitsLocked(i, now) {
			if c, ok := sp.topicColors[e.Topic]; ok && validTopicColor(c) {
				seenActive[e.Topic] = true
				activeOrder = append(activeOrder, c)
			}
		}
	}
	if len(sp.st.Held) > 0 {
		quoted := sp.quotesLocked()
		for i := len(sp.st.Held) - 1; i >= 0; i-- {
			e := sp.peekHeldEntryLocked(sp.st.Held[i])
			if e == nil || e.Removed || !isMainThread(e.Thread) || e.Topic == "" || seenActive[e.Topic] {
				continue
			}
			if sp.heldWaitsLocked(e, now, quoted) {
				if c, ok := sp.topicColors[e.Topic]; ok && validTopicColor(c) {
					seenActive[e.Topic] = true
					activeOrder = append(activeOrder, c)
				}
			}
		}
	}
	// 2. Running worker topics (deterministic order: newest CreatedAt, then Name).
	type wTopic struct {
		name string
		at   time.Time
	}
	var running []wTopic
	for _, w := range sp.st.Workers {
		if w == nil || w.Topic == "" || seenActive[w.Topic] || !workerRunning(w) {
			continue
		}
		running = append(running, wTopic{name: w.Topic, at: w.CreatedAt})
	}
	slices.SortFunc(running, func(a, b wTopic) int {
		if c := b.at.Compare(a.at); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	for _, wt := range running {
		if seenActive[wt.name] {
			continue
		}
		if c, ok := sp.topicColors[wt.name]; ok && validTopicColor(c) {
			seenActive[wt.name] = true
			activeOrder = append(activeOrder, c)
		}
	}

	if hasExisting && validTopicColor(existing) {
		var used [topicColors + 1]bool
		uniqueUsed := 0
		for _, c := range activeOrder {
			if validTopicColor(c) && !used[c] {
				used[c] = true
				uniqueUsed++
			}
		}
		if !used[existing] || uniqueUsed >= topicColors {
			return existing
		}
	}

	// 3. Recent visible topics in memory (newest first).
	seenVis := map[string]bool{name: true}
	var visibleOrder []int
	visibleOrder = append(visibleOrder, activeOrder...)
	for k := range seenActive {
		seenVis[k] = true
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e == nil || e.Removed || !isMainThread(e.Thread) || e.Topic == "" || seenVis[e.Topic] {
			continue
		}
		if c, ok := sp.topicColors[e.Topic]; ok && validTopicColor(c) {
			seenVis[e.Topic] = true
			visibleOrder = append(visibleOrder, c)
		}
	}

	c := pickTopicColor(name, activeOrder, visibleOrder)
	sp.topicColors[name] = c
	sp.persistTopicColorsLocked(map[string]int{name: c})
	return c
}

// assignTopicViewsColorsLocked fills each topicView's Color from persisted
// mappings, resolves persisted active-topic collisions whenever an unused
// active slot exists (preferring established/older active topics to keep their
// colors), assigns collision-avoiding colors for newly seen topics, and
// persists all newly assigned or reassigned colors in a single batch.
func (sp *Super) assignTopicViewsColorsLocked(out []topicView) {
	if len(out) == 0 {
		return
	}
	if sp.topicColors == nil {
		sp.topicColors = map[string]int{}
	}

	// Sub-pass A: count distinct persisted colors among currently active topics.
	var persistedActive [topicColors + 1]bool
	uniqueActive := 0
	for i := range out {
		if out[i].State == topicDone {
			continue
		}
		if c, ok := sp.topicColors[out[i].Name]; ok && validTopicColor(c) && !persistedActive[c] {
			persistedActive[c] = true
			uniqueActive++
		}
	}

	// Sub-pass B: keep older/established active topics on their persisted color;
	// only clear a colliding newer active topic for reassignment when an unused
	// active slot exists (uniqueActive < topicColors).
	var keptActive [topicColors + 1]bool
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].State == topicDone {
			continue
		}
		c, ok := sp.topicColors[out[i].Name]
		if !ok || !validTopicColor(c) {
			continue
		}
		if !keptActive[c] {
			keptActive[c] = true
			out[i].Color = c
			continue
		}
		if uniqueActive < topicColors {
			// Reserve one free slot for this colliding active topic; Pass 2 picks it.
			uniqueActive++
		} else {
			out[i].Color = c
		}
	}

	// Fill persisted colors for done topics and build display-order reference lists.
	activeOrder := make([]int, 0, len(out))
	visibleOrder := make([]int, 0, len(out))
	for i := range out {
		if out[i].State == topicDone {
			if c, ok := sp.topicColors[out[i].Name]; ok && validTopicColor(c) {
				out[i].Color = c
			}
		}
		if out[i].Color != 0 {
			visibleOrder = append(visibleOrder, out[i].Color)
			if out[i].State != topicDone {
				activeOrder = append(activeOrder, out[i].Color)
			}
		}
	}

	newly := map[string]int{}
	// Assign unassigned and collision-cleared active topics first.
	for i := range out {
		if out[i].Color != 0 || out[i].State == topicDone {
			continue
		}
		c := pickTopicColor(out[i].Name, activeOrder, visibleOrder)
		out[i].Color = c
		sp.topicColors[out[i].Name] = c
		newly[out[i].Name] = c
		activeOrder = append([]int{c}, activeOrder...)
		visibleOrder = append([]int{c}, visibleOrder...)
	}
	// Assign remaining done topics avoiding both active and visible colors.
	for i := range out {
		if out[i].Color != 0 {
			continue
		}
		c := pickTopicColor(out[i].Name, visibleOrder, visibleOrder)
		out[i].Color = c
		sp.topicColors[out[i].Name] = c
		newly[out[i].Name] = c
		visibleOrder = append([]int{c}, visibleOrder...)
	}

	if len(newly) > 0 {
		sp.persistTopicColorsLocked(newly)
	}
}

// topicColorForReadLocked returns a topic's persisted color if known, otherwise
// falls back to the deterministic hash without writing to SQLite.
func (sp *Super) topicColorForReadLocked(name string) int {
	if c, ok := sp.topicColors[name]; ok && validTopicColor(c) {
		return c
	}
	return topicColor(name)
}

func (sp *Super) persistedTopicColorsForEntriesLocked(es []*Entry) map[string]int {
	if len(sp.topicColors) == 0 || len(es) == 0 {
		return nil
	}
	var out map[string]int
	for _, e := range es {
		if e == nil || e.Topic == "" {
			continue
		}
		if c, ok := sp.topicColors[e.Topic]; ok && validTopicColor(c) {
			if out == nil {
				out = map[string]int{}
			}
			out[e.Topic] = c
		}
	}
	return out
}
