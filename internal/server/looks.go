package server

import (
	"sync"

	"hermelien/internal/protocol"
)

// looks owns every agent's display state: name, title, colour and picture.
// It is seeded from Config in New and updated by refreshLook, so Config
// itself is never written after New.
type looks struct {
	mu      sync.RWMutex
	info    map[string]protocol.Agent
	avatars map[string]Avatar
}

// set stores an agent's look and reports whether anything changed. It
// normalises: the id is set, and the name defaults to the id. A non-nil
// avatar with data supplies the picture and the Avatar URL; otherwise the
// stored picture is removed.
func (l *looks) set(id string, a protocol.Agent, av *Avatar) (protocol.Agent, bool) {
	a.ID = id
	if a.Name == "" {
		a.Name = id
	}
	hasPic := av != nil && av.Data != nil
	if hasPic {
		a.Avatar = av.URL(id)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	old, had := l.info[id]
	changed := !had || !sameLook(old, a)
	if changed {
		if l.info == nil {
			l.info = map[string]protocol.Agent{}
		}
		if l.avatars == nil {
			l.avatars = map[string]Avatar{}
		}
		l.info[id] = a
		if hasPic {
			l.avatars[id] = *av
		} else {
			delete(l.avatars, id)
		}
	}
	return a, changed
}

// get returns an agent's look; an unknown agent is shown by its id.
func (l *looks) get(id string) protocol.Agent {
	l.mu.RLock()
	a, ok := l.info[id]
	l.mu.RUnlock()
	if !ok {
		return protocol.Agent{ID: id, Name: id}
	}
	return a
}

// avatar returns an agent's picture.
func (l *looks) avatar(id string) (Avatar, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	av, ok := l.avatars[id]
	return av, ok
}

// seed loads the looks Config starts with, for the agents that exist.
func (l *looks) seed(cfg Config, agents map[string]*agent) {
	for id := range agents {
		var av *Avatar
		if a, ok := cfg.AgentAvatars[id]; ok {
			av = &a
		}
		l.set(id, cfg.AgentInfo[id], av)
	}
}

// sameLook reports whether a and b look the same: name, title, avatar,
// color and shape (not status or unread).
func sameLook(a, b protocol.Agent) bool {
	return a.Name == b.Name && a.Title == b.Title && a.Avatar == b.Avatar && a.Color == b.Color && a.Shape == b.Shape
}
