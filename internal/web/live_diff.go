package web

import "encoding/json"

// QueueView is one rendered queue fragment, ready to compare.
type QueueView struct {
	Banner           string
	SmartQueueOn     bool
	Divider          bool
	TableAbsent      bool
	SnapshotHTML     string
	Rows             []QueueRow
	NextPrinter      string
	NextPrinterKnown bool
}

// QueueRow is one ordered job row. HTML is already the row markup.
type QueueRow struct {
	ID      string
	Section string
	HTML    string
}

// LiveMessage is one socket frame produced by Diff, a data-status frame, or a
// next-printer frame. The wire object uses type, and html, id, section, before,
// or text when that frame has them.
type LiveMessage struct {
	Type        string  `json:"type"`
	ID          string  `json:"id,omitempty"`
	Section     string  `json:"section,omitempty"`
	Before      string  `json:"before,omitempty"`
	HTML        string  `json:"html,omitempty"`
	Text        string  `json:"text"`
	NextPrinter *string `json:"nextPrinter,omitempty"`
}

// MarshalJSON writes the fields for this frame. An upsert always includes before,
// including when it is empty, because empty means the row is last in its section.
// A data-status frame always includes text, including when it is empty.
// A next-printer frame always includes text, including when it is empty.
func (m LiveMessage) MarshalJSON() ([]byte, error) {
	switch m.Type {
	case "upsert":
		return json.Marshal(struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Section string `json:"section"`
			Before  string `json:"before"`
			HTML    string `json:"html"`
		}{m.Type, m.ID, m.Section, m.Before, m.HTML})
	case "remove":
		return json.Marshal(struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}{m.Type, m.ID})
	case "data-status", "next-printer":
		return json.Marshal(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{m.Type, m.Text})
	default:
		return json.Marshal(struct {
			Type        string  `json:"type"`
			HTML        string  `json:"html"`
			NextPrinter *string `json:"nextPrinter,omitempty"`
		}{m.Type, m.HTML, m.NextPrinter})
	}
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
	upsert := rowsToUpsert(previous.Rows, next.Rows, prevByID, nextByID, prevAt)
	for i, row := range next.Rows {
		if !upsert[i] {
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

// rowsToUpsert reports which rows of next need an upsert.
// A new row, a section change, or a changed stable successor is a position upsert.
// A row that kept its section is also a position upsert when its old and new stable
// successors are the same id and that successor is already a position upsert.
// That repeats to a fixed point, so a moved block that keeps its internal order
// upserts the interior rows. An html-only upsert is not a position upsert and does not cascade.
func rowsToUpsert(previous, next []QueueRow, prevByID, nextByID map[string]QueueRow, prevAt map[string]int) []bool {
	include := make([]bool, len(next))
	position := make(map[string]bool, len(next))
	// sameSucc is the stable successor when this row kept its section and that id did not change.
	sameSucc := make([]string, len(next))
	for i, row := range next {
		old, seen := prevByID[row.ID]
		var oldSucc string
		if seen {
			oldSucc = stableNext(previous, prevAt[row.ID], prevByID, nextByID)
		}
		newSucc := stableNext(next, i, prevByID, nextByID)
		kept := seen && old.Section == row.Section
		if kept && oldSucc == newSucc {
			sameSucc[i] = newSucc
		}
		switch {
		case !kept || oldSucc != newSucc:
			include[i] = true
			position[row.ID] = true
		case old.HTML != row.HTML:
			include[i] = true
		}
	}
	for {
		added := false
		for i, row := range next {
			succ := sameSucc[i]
			if include[i] || succ == "" || !position[succ] {
				continue
			}
			include[i] = true
			position[row.ID] = true
			added = true
		}
		if !added {
			break
		}
	}
	return include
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
