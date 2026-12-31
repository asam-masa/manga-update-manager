package application

import (
	"sort"
	"sync"
	"time"
)

type CoverProgressObservation struct {
	OperationID         string
	WorkID              int64
	Kind                string
	Stage               string
	Timed               bool
	ElapsedMilliseconds int64
}

type coverProgressEntry struct {
	observation CoverProgressObservation
	started     time.Time
}

// This lock only protects in-memory observations, never App lifetime or I/O.
type CoverProgressState struct {
	mu     sync.Mutex
	active map[string]*coverProgressEntry
	now    func() time.Time // fixed before use in tests; otherwise time.Now
}

func (p *CoverProgressState) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *CoverProgressState) Begin(id string, workID int64, kind string) (CoverProgress, func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == nil {
		p.active = make(map[string]*coverProgressEntry)
	}
	if _, exists := p.active[id]; exists {
		return nil, func() {}, false
	}
	entry := &coverProgressEntry{observation: CoverProgressObservation{OperationID: id, WorkID: workID, Kind: kind}}
	p.active[id] = entry
	notify := func(stage CoverProgressStage) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.active[id] != entry {
			return
		}
		entry.observation.Stage = string(stage)
		if !entry.observation.Timed && (kind != "select" || stage == CoverProgressGenerating) {
			entry.observation.Timed = true
			entry.started = p.clock()
		}
	}
	finish := func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.active[id] == entry {
			delete(p.active, id)
		}
	}
	return notify, finish, true
}

func (p *CoverProgressState) Snapshot() []CoverProgressObservation {
	p.mu.Lock()
	result := make([]CoverProgressObservation, 0, len(p.active))
	now := p.clock()
	for _, entry := range p.active {
		if entry.observation.Stage == "" {
			continue
		} // No admitted step has been observed.
		observation := entry.observation
		if observation.Timed {
			observation.ElapsedMilliseconds = now.Sub(entry.started).Milliseconds()
			if observation.ElapsedMilliseconds < 0 {
				observation.ElapsedMilliseconds = 0
			}
		}
		result = append(result, observation)
	}
	p.mu.Unlock()
	sort.Slice(result, func(i, j int) bool { return result[i].OperationID < result[j].OperationID })
	return result
}
