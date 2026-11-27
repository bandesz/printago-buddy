package web

// QueueView is one rendered queue fragment, ready to compare.
type QueueView struct {
	Banner       string
	SmartQueueOn bool
	Divider      bool
	TableAbsent  bool
	SnapshotHTML string
	Rows         []QueueRow
}

// QueueRow is one ordered job row. HTML is already the row markup.
type QueueRow struct {
	ID      string
	Section string
	HTML    string
}

// LiveMessage is one socket frame produced by Diff.
type LiveMessage struct {
	Type    string
	ID      string
	Section string
	Before  string
	HTML    string
}

// Diff returns the messages that turn previous into next.
// A nil previous view, or a change to the banner, smart-queue switch, divider,
// or table presence, yields a single snapshot. Otherwise it returns removes
// for disappeared ids, then upserts in reverse display order.
func Diff(previous, next *QueueView) []LiveMessage {
	if previous == nil || structureChanged(previous, next) {
		return []LiveMessage{{
			Type: "snapshot",
			HTML: next.SnapshotHTML,
		}}
	}

	prevByID := make(map[string]QueueRow, len(previous.Rows))
	prevAt := make(map[string]int, len(previous.Rows))
	for i, row := range previous.Rows {
		prevByID[row.ID] = row
		prevAt[row.ID] = i
	}
	nextByID := make(map[string]QueueRow, len(next.Rows))
	for _, row := range next.Rows {
		nextByID[row.ID] = row
	}

	var msgs []LiveMessage
	for _, row := range previous.Rows {
		if _, ok := nextByID[row.ID]; !ok {
			msgs = append(msgs, LiveMessage{Type: "remove", ID: row.ID})
		}
	}

	var upserts []LiveMessage
	for i, row := range next.Rows {
		if !rowChanged(previous.Rows, next.Rows, i, prevByID, nextByID, prevAt) {
			continue
		}
		upserts = append(upserts, LiveMessage{
			Type:    "upsert",
			ID:      row.ID,
			Section: row.Section,
			Before:  nextInSection(next.Rows, i),
			HTML:    row.HTML,
		})
	}
	for i := len(upserts) - 1; i >= 0; i-- {
		msgs = append(msgs, upserts[i])
	}
	return msgs
}

func structureChanged(previous, next *QueueView) bool {
	return previous.Banner != next.Banner ||
		previous.SmartQueueOn != next.SmartQueueOn ||
		previous.Divider != next.Divider ||
		previous.TableAbsent != next.TableAbsent
}

func rowChanged(previous, next []QueueRow, i int, prevByID, nextByID map[string]QueueRow, prevAt map[string]int) bool {
	row := next[i]
	old, ok := prevByID[row.ID]
	if !ok || old.HTML != row.HTML || old.Section != row.Section {
		return true
	}
	return stableNext(previous, prevAt[row.ID], prevByID, nextByID) != stableNext(next, i, prevByID, nextByID)
}

// nextInSection is the following row in the same section, or "" at the end of that section.
func nextInSection(rows []QueueRow, i int) string {
	section := rows[i].Section
	for j := i + 1; j < len(rows); j++ {
		if rows[j].Section == section {
			return rows[j].ID
		}
	}
	return ""
}

// stableNext is the next same-section row that kept its section. New and
// departing rows are skipped so an insert or delete does not move its neighbors.
func stableNext(rows []QueueRow, i int, prevByID, nextByID map[string]QueueRow) string {
	section := rows[i].Section
	for j := i + 1; j < len(rows); j++ {
		if rows[j].Section != section {
			continue
		}
		if keptSection(rows[j].ID, prevByID, nextByID) {
			return rows[j].ID
		}
	}
	return ""
}

func keptSection(id string, prevByID, nextByID map[string]QueueRow) bool {
	prev, inPrev := prevByID[id]
	next, inNext := nextByID[id]
	return inPrev && inNext && prev.Section == next.Section
}
