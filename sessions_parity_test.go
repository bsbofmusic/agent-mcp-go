package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (m *SessionManager) start(c Config, in CommandInput) (*Session, error) {
	return m.startForOwner(c, in, "")
}

func (s *Session) wait(ms int) CommandOutput {
	out, _ := s.waitContext(context.Background(), ms)
	return out
}

func (s *Session) write(chars string) error {
	_, err := s.writeContext(context.Background(), chars)
	return err
}

func TestSessionIDAndInteractiveStdin(t *testing.T) {
	app, _, _ := testApp(t)
	s, e := app.sessions.start(app.config.Get(), CommandInput{
		Cmd:     "read value; printf 'ANSWER=%s' \"$value\"",
		Workdir: app.config.Get().WorkRoot, YieldTimeMS: 250,
	})
	if e != nil {
		t.Fatal(e)
	}
	out := s.wait(250)
	if out.Finished || out.SessionID <= 0 {
		t.Fatalf("expected live numeric session %#v", out)
	}
	if e = s.write("demo\n"); e != nil {
		t.Fatal(e)
	}
	out = s.wait(3000)
	if !out.Finished || !strings.Contains(out.Output, "ANSWER=demo") {
		t.Fatalf("interactive output failed %#v", out)
	}
	if out.WallTimeSeconds <= 0 {
		t.Fatal("missing elapsed time")
	}
	if got, e := app.sessions.get(s.ID); e != nil || got != s {
		t.Fatal("numeric session lookup broken")
	}
}

func TestSessionGuardAndTimeout(t *testing.T) {
	app, _, _ := testApp(t)
	if _, e := app.sessions.start(app.config.Get(), CommandInput{Cmd: "echo hi", Shell: "fish"}); e == nil {
		t.Fatal("unsupported shell must be rejected")
	}
	s, e := app.sessions.start(app.config.Get(), CommandInput{Cmd: "sleep 3", TimeoutSeconds: 1})
	if e != nil {
		t.Fatal(e)
	}
	defer s.stop()
	out := s.wait(3000)
	if !out.Finished {
		t.Fatal("timed-out shell not stopped")
	}
	if time.Since(s.started) > 5*time.Second {
		t.Fatal("shell timeout exceeded")
	}
}

// The shell is a plain pipe transport. There is no pty and no switch for one:
// neither the internal command input nor the advertised schema may carry a tty
// field, and a caller that sends one gets an explicit schema rejection rather
// than a silently ignored flag.
func TestShellHasNoTTYSwitch(t *testing.T) {
	if _, found := reflect.TypeOf(CommandInput{}).FieldByName("TTY"); found {
		t.Fatal("CommandInput must not carry a TTY field")
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(CommandInput{}), reflect.TypeOf(ShellInput{})} {
		for i := 0; i < typ.NumField(); i++ {
			if tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]; tag == "tty" {
				t.Fatalf("%s exposes a tty json field", typ.Name())
			}
		}
	}
	a, _, _ := testApp(t)
	server := mcp.NewServer(&mcp.Implementation{Name: "no-tty", Version: "1"}, nil)
	a.registerAllTools(server)
	cs := contractClient(t, server)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name != "shell" {
			continue
		}
		found = true
		props, _ := contractJSON(t, tool.InputSchema)["properties"].(map[string]any)
		if len(props) == 0 {
			t.Fatal("shell advertises no input properties")
		}
		if _, ok := props["tty"]; ok {
			t.Fatal("shell input schema advertises tty")
		}
	}
	if !found {
		t.Fatal("shell tool not listed")
	}
	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "shell",
		Arguments: map[string]any{"action": "exec", "cmd": "echo hi", "tty": true},
	})
	var text string
	if result != nil && len(result.Content) > 0 {
		if c, ok := result.Content[0].(*mcp.TextContent); ok {
			text = c.Text
		}
	}
	if err == nil && (result == nil || !result.IsError || !strings.Contains(text, "tty")) {
		t.Fatalf("tty=true must be rejected by the input schema, got err=%v text=%q", err, text)
	}
}
