package main

import "testing"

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
