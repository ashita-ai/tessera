package localreview

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// Store only identities. A checkpoint never stores a path, a payload or
// a verdict that could override a fresh review of the tracked sources.
type RepairSnapshot struct {
	Version int      `json:"version"`
	Review  string   `json:"review_id"`
	Base    string   `json:"base_commit"`
	Freeze  bool     `json:"freeze"`
	Gaps    bool     `json:"incomplete"`
	Keys    []string `json:"keys"`
	Digest  string   `json:"digest"`
}

const maxRepairKeys = 16384

var repairID = regexp.MustCompile("^[a-f0-9]{20}$")
var repairReviewID = regexp.MustCompile("^[a-f0-9]{32}$")

func (s RepairSnapshot) checksum() string {
	s.Digest = ""
	data, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s RepairSnapshot) validate() error {
	if s.Version != 1 || !reviewObjectID.MatchString(s.Base) || !repairReviewID.MatchString(s.Review) || len(s.Keys) > maxRepairKeys ||
		s.Keys == nil || s.Digest != s.checksum() || slices.ContainsFunc(s.Keys, func(k string) bool { return !repairID.MatchString(k) }) {
		return errors.New("invalid repair snapshot. Use an intact report from tessera repair --snapshot")
	}
	return nil
}

// A base coordinate is stable across candidate edits. Reader-first
// findings originate on the candidate and can move after a line insertion.
// Both detectors emit at most one lead per consumer, operation and field.
func repairKey(f BriefFinding) string {
	if f.sql != nil {
		file, _ := splitFileLine(f.sql.Path)
		return findingID(f.Kind, f.Rule, file, f.sql.Relation, f.sql.Column)
	}
	if len(f.Evidence) > 0 && (f.Rule == "NEW_SDK_ROUTE" || f.Rule == "NEW_ROUTE_CALL" || f.Rule == "GO_RESPONSE_READER_FIRST") {
		e := f.Evidence[0]
		return findingID(f.Kind, f.Rule, e.Producer, f.Operation, e.Consumer, f.Field)
	}
	return f.ID
}

func snapshotFor(b Brief, gaps bool) RepairSnapshot {
	s := RepairSnapshot{Version: 1, Review: b.ReviewID, Base: b.Base, Freeze: b.Freeze, Gaps: gaps, Keys: make([]string, len(b.Findings))}
	for i, f := range b.Findings {
		s.Keys[i] = repairKey(f)
	}
	s.Digest = s.checksum()
	return s
}

type RepairDelta struct {
	Since      string   `json:"since"`
	Remaining  int      `json:"remaining"`
	Introduced int      `json:"introduced"`
	Resolved   int      `json:"resolved"`
	Unverified int      `json:"unverified"`
	Missing    []string `json:"no_longer_reported,omitempty"`
	Other      int      `json:"other_missing,omitempty"`
}

func compareRepairs(before, after RepairSnapshot, limit int) (*RepairDelta, []string, error) {
	if before.Base != after.Base || before.Freeze != after.Freeze {
		return nil, nil, errors.New("repair comparison requires the same base_commit and freeze policy")
	}
	d := &RepairDelta{Since: before.Review}
	counts := make(map[string]int, len(before.Keys))
	for _, key := range before.Keys {
		counts[key]++
	}
	states := make([]string, len(after.Keys))
	for i, key := range after.Keys {
		if counts[key] > 0 {
			d.Remaining++
			counts[key]--
			states[i] = "remaining"
		} else if before.Gaps {
			d.Unverified++
			states[i] = "newly_visible"
		} else {
			d.Introduced++
			states[i] = "introduced"
		}
	}
	for _, key := range before.Keys {
		if counts[key] == 0 {
			continue
		}
		counts[key]--
		if after.Gaps {
			d.Unverified++
		} else {
			d.Resolved++
		}
		if len(d.Missing) < limit {
			d.Missing = append(d.Missing, key)
		} else {
			d.Other++
		}
	}
	return d, states, nil
}

func (p *Project) previousRepair(id string) (*RepairSnapshot, error) {
	if id == "" {
		return nil, nil
	}
	for _, prev := range p.repairs {
		if prev != nil && prev.Review == id {
			return prev, nil
		}
	}
	return nil, errors.New("unknown or expired since value. Use a recent tessera_repair review_id from this session or start again without since")
}

func (p *Project) rememberRepair(s *RepairSnapshot) {
	if p.repairs[0] != nil && p.repairs[0].Review == s.Review {
		return
	}
	p.repairs[1], p.repairs[0] = p.repairs[0], s
}

// Missing or partial evidence must never look like a verified repair.
func repairGaps(b Brief, incomplete bool) bool {
	return incomplete || b.Coverage.SQLPartial || b.Coverage.ServerConsumers == "failed" || b.Coverage.ServerConsumers == "partial"
}
