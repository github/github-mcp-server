package github

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"slices"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

// activityPosition tracks timestamped records. Several records can arrive in
// one second, even on opposite sides of a poll. Keep their ID fingerprints
// rather than assuming GitHub node IDs or commit hashes are ordered.
type activityPosition struct {
	At   int64    `json:"t"`
	Seen []uint64 `json:"s,omitempty"`
}

// Leave room for HTTP validators and the envelope in the 2 KiB cursor.
const maxActivityTies = 48

func (p *activityPosition) consume(records []events.Occurrence, req events.PollRequest) events.PollResult {
	slices.SortStableFunc(records, func(a, b events.Occurrence) int {
		return cmp.Compare(a.Timestamp.Unix(), b.Timestamp.Unix())
	})
	var result events.PollResult
	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}
	for _, record := range records {
		at := record.Timestamp.Unix()
		hash := sha256.Sum256([]byte(record.EventID))
		id := binary.BigEndian.Uint64(hash[:8])
		if at < p.At || at == p.At && slices.Contains(p.Seen, id) {
			continue
		}
		if at == p.At && len(p.Seen) > maxActivityTies {
			result.Truncated = true
			continue
		}
		if req.State != nil && !record.Timestamp.Before(floor) && len(result.Events) == req.MaxEvents {
			result.HasMore = true
			break
		}
		if at > p.At {
			p.At, p.Seen = at, nil
		}
		p.Seen = append(p.Seen, id)
		if len(p.Seen) > maxActivityTies {
			result.Truncated = true
		}
		if req.State == nil {
			continue
		}
		if record.Timestamp.Before(floor) {
			result.Truncated = true
			continue
		}
		result.Events = append(result.Events, record)
	}
	return result
}

func decodeActivityPosition(state json.RawMessage, p *activityPosition) error {
	if state != nil && (string(state) == "null" || json.Unmarshal(state, p) != nil || p.At < 0 || len(p.Seen) > maxActivityTies+1) {
		return events.InvalidParams("invalid activity cursor")
	}
	return nil
}
