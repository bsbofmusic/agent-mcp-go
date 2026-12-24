package main

import (
	"testing"
	"time"
)

func TestFinishedSessionsPrunedOnStartAndExit(t *testing.T) {
	app, _, _ := testApp(t)
	m := NewSessionManager()
	now := time.Now()
	m.sessions[0] = &Session{finished: now.Add(-time.Hour), output: &boundedBuffer{}}
	for id := int64(1); id <= 65; id++ {
		m.sessions[id] = &Session{finished: now.Add(time.Duration(id-100) * time.Second), output: &boundedBuffer{}}
	}
	// Hold the new session open until the start-time eviction is observable.
	s, err := m.start(app.config.Get(), CommandInput{Cmd: "read line"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	for _, id := range []int64{0, 1} {
		if _, err := m.get(id); err == nil {
			t.Errorf("kept old session %d on start", id)
		}
	}
	if _, err := m.get(2); err != nil {
		t.Fatal("running session counted against finished limit")
	}
	if err := s.write("done\n"); err != nil {
		t.Fatal(err)
	}
	<-s.done
	if _, err := m.get(2); err == nil || len(m.sessions) != 64 || m.sessions[s.ID] != s {
		t.Fatalf("expected newest 64 sessions after exit, got %d", len(m.sessions))
	}
}

func TestFinishedSessionsBoundRetainedOutput(t *testing.T) {
	app, _, _ := testApp(t)
	m := NewSessionManager()
	for id := int64(1); id <= 5; id++ {
		b := newShellBuffer(4<<20, 1<<20)
		b.b.Grow(b.limit) // A drained buffer still holds this allocation.
		m.sessions[id] = &Session{finished: time.Now().Add(-time.Minute + time.Duration(id)*time.Second), output: b}
	}
	s, err := m.start(app.config.Get(), CommandInput{Cmd: "true"})
	if err != nil {
		t.Fatal(err)
	}
	<-s.done
	if len(m.sessions) != 5 || m.sessions[1] != nil || m.sessions[2] == nil {
		t.Fatalf("expected only oldest output evicted, got %d sessions", len(m.sessions))
	}
}

func TestShellStopStillExiting(t *testing.T) {
	app, _, _ := testApp(t)
	s := &Session{ID: 42, done: make(chan struct{}), cancel: func() {}}
	app.sessions.sessions[s.ID] = s
	defer close(s.done)
	obj, _, res := shellTextOf(t, app, map[string]any{"action": "stop", "session_id": s.ID})
	if res.IsError || obj["finished"] != false || obj["session_id"] != float64(s.ID) || obj["output"] != "termination requested (process still exiting)" {
		t.Fatalf("premature stop receipt: %v", obj)
	}
}
