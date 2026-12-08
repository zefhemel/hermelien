package hermes_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/rectest"
)

// recordedRequest is one request the client sent in a recording.
type recordedRequest struct {
	Method string
	Params json.RawMessage
}

// recordedHandshakes lists, per recorded connection in order, the client's
// requests up to and including its first session.resume (nil for a
// connection that never resumed the Bot Chat).
func recordedHandshakes(t *testing.T, path string) [][]recordedRequest {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	byConn := map[int][]recordedRequest{}
	resumed := map[int]bool{}
	var order []int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var l struct {
			Dir   string `json:"dir"`
			Conn  int    `json:"conn"`
			Frame struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			} `json:"frame"`
		}
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if l.Conn == 0 {
			l.Conn = 1
		}
		if _, ok := byConn[l.Conn]; !ok {
			byConn[l.Conn] = nil
			order = append(order, l.Conn)
		}
		if l.Dir != "out" || l.Frame.Method == "" || resumed[l.Conn] {
			continue
		}
		byConn[l.Conn] = append(byConn[l.Conn], recordedRequest{l.Frame.Method, l.Frame.Params})
		resumed[l.Conn] = l.Frame.Method == "session.resume"
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	var out [][]recordedRequest
	for _, c := range order {
		if !resumed[c] {
			out = append(out, nil)
			continue
		}
		out = append(out, byConn[c])
	}
	return out
}

// checkOpenSession runs OpenSession against a gateway replaying path, once
// per recorded connection, and expects the requests the gateway saw to be
// the recorded handshake, params included. A recorded events.since before
// the resume is replayed through BeforeResume, as a reconnecting Agent does.
func checkOpenSession(t *testing.T, path string) {
	t.Helper()
	gw := fakegw.New(path)
	defer gw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i, want := range recordedHandshakes(t, path) {
		c, err := hermes.Dial(ctx, gw.AttachResult())
		if err != nil {
			t.Fatal(err)
		}
		before := len(gw.Requests())
		if want != nil {
			var caps struct {
				ServerRequests bool `json:"server_requests"`
				Client         struct {
					Name, Version, Kind string
				} `json:"client"`
			}
			if want[0].Method != "client.capabilities" || json.Unmarshal(want[0].Params, &caps) != nil {
				t.Fatalf("conn %d: recorded handshake starts with %s", i+1, want[0].Method)
			}
			info := hermes.ClientInfo{Name: caps.Client.Name, Version: caps.Client.Version, Kind: caps.Client.Kind, ServerRequests: caps.ServerRequests}
			var opts []hermes.SessionOption
			for _, r := range want {
				if r.Method != "session.events.since" {
					continue
				}
				var p struct {
					LastSeen    int64  `json:"last_seen"`
					ReplayEpoch string `json:"replay_epoch"`
				}
				if err := json.Unmarshal(r.Params, &p); err != nil {
					t.Fatal(err)
				}
				opts = append(opts, hermes.BeforeResume(func(ctx context.Context, s *hermes.Session) error {
					_, err := s.EventsSince(ctx, p.ReplayEpoch, p.LastSeen)
					return err
				}))
			}
			s, _, err := hermes.OpenSession(ctx, c, info, opts...)
			if err != nil {
				t.Fatalf("conn %d: OpenSession: %v", i+1, err)
			}
			if s.ID == "" {
				t.Errorf("conn %d: no session id", i+1)
			}
			got := gw.Requests()[before:]
			if len(got) != len(want) {
				t.Fatalf("conn %d: sent %d requests %v, recorded %d %v", i+1, len(got), methodsOf(got), len(want), want)
			}
			for j := range want {
				if got[j].Method != want[j].Method || !jsonEqual(t, got[j].Params, want[j].Params) {
					t.Errorf("conn %d request %d: sent %s %s, recorded %s %s", i+1, j+1, got[j].Method, got[j].Params, want[j].Method, want[j].Params)
				}
			}
		}
		c.Close()
	}
}

func methodsOf(fs []hermes.Frame) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Method)
	}
	return out
}

func jsonEqual(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// The recordings are valid only while OpenSession (the Agent's handshake)
// sends what the probe recorded.
func TestOpenSessionSendsTheRecordedHandshake(t *testing.T) {
	for _, name := range []string{
		"chat", "markdown", "long", "tools", "history", "replay", "dupe",
		"approval", "clarify", "clarify-batch", "subagent", "process", "queue", "queue-steer",
	} {
		t.Run(name, func(t *testing.T) {
			checkOpenSession(t, rectest.Path(t, recDir+name+".jsonl"))
		})
	}
}

// A synthetic recording covers what the recordings do not: creating the
// Bot Chat, and a reconnect that replays before it resumes.
func TestOpenSessionSendsTheSyntheticHandshake(t *testing.T) {
	lines := []string{
		`{"dir":"in","t_ms":0,"conn":1,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready"}}}`,
		`{"dir":"out","t_ms":1,"conn":1,"frame":{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{"server_requests":true,"client":{"name":"hermelien","version":"0.1.0","kind":"webapp"}}}}`,
		`{"dir":"in","t_ms":2,"conn":1,"frame":{"jsonrpc":"2.0","id":1,"result":{"ok":true}}}`,
		`{"dir":"out","t_ms":3,"conn":1,"frame":{"jsonrpc":"2.0","id":2,"method":"session.list","params":{"title":"Bot Chat","include_hidden":true}}}`,
		`{"dir":"in","t_ms":4,"conn":1,"frame":{"jsonrpc":"2.0","id":2,"result":{"sessions":[]}}}`,
		`{"dir":"out","t_ms":5,"conn":1,"frame":{"jsonrpc":"2.0","id":3,"method":"session.create","params":{"title":"Bot Chat","hidden":true,"follow_profile_config":true,"source":"gui"}}}`,
		`{"dir":"in","t_ms":6,"conn":1,"frame":{"jsonrpc":"2.0","id":3,"result":{"session_id":"rt1","stored_session_id":"bc1"}}}`,
		`{"dir":"out","t_ms":7,"conn":1,"frame":{"jsonrpc":"2.0","id":4,"method":"session.resume","params":{"session_id":"bc1","omit_messages":true}}}`,
		`{"dir":"in","t_ms":8,"conn":1,"frame":{"jsonrpc":"2.0","id":4,"result":{"session_id":"bc1","replay_epoch":"e1","last_sequence":3}}}`,
		`{"dir":"in","t_ms":9,"conn":2,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready"}}}`,
		`{"dir":"out","t_ms":10,"conn":2,"frame":{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{"server_requests":true,"client":{"name":"hermelien","version":"0.1.0","kind":"webapp"}}}}`,
		`{"dir":"in","t_ms":11,"conn":2,"frame":{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"unknown method"}}}`,
		`{"dir":"out","t_ms":12,"conn":2,"frame":{"jsonrpc":"2.0","id":2,"method":"session.list","params":{"title":"Bot Chat","include_hidden":true}}}`,
		`{"dir":"in","t_ms":13,"conn":2,"frame":{"jsonrpc":"2.0","id":2,"result":{"sessions":[{"id":"old","resolved_id":"bc1","title":"Bot Chat"}]}}}`,
		`{"dir":"out","t_ms":14,"conn":2,"frame":{"jsonrpc":"2.0","id":3,"method":"session.events.since","params":{"session_id":"bc1","last_seen":3,"replay_epoch":"e1"}}}`,
		`{"dir":"in","t_ms":15,"conn":2,"frame":{"jsonrpc":"2.0","id":3,"result":{"events":[],"latest_seq":3,"replay_epoch":"e1"}}}`,
		`{"dir":"out","t_ms":16,"conn":2,"frame":{"jsonrpc":"2.0","id":4,"method":"session.resume","params":{"session_id":"bc1","omit_messages":true}}}`,
		`{"dir":"in","t_ms":17,"conn":2,"frame":{"jsonrpc":"2.0","id":4,"result":{"session_id":"bc1","replay_epoch":"e1","last_sequence":3}}}`,
	}
	path := filepath.Join(t.TempDir(), "handshake.jsonl")
	var data []byte
	for _, l := range lines {
		data = append(data, l...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	checkOpenSession(t, path)
}

// The Agent opens the Bot Chat with OpenSession: on a fresh start it sends
// the recorded handshake's methods, in order.
func TestAgentSetupSendsTheRecordedHandshake(t *testing.T) {
	path := rectest.Path(t, recDir+"chat.jsonl")
	want := recordedHandshakes(t, path)[0]
	s := fakegw.New(path)
	defer s.Close()
	startAgent(t, s)
	got := s.Requests()
	if len(got) < len(want) {
		t.Fatalf("sent %v, want %v first", methodsOf(got), want)
	}
	for i, r := range want {
		if got[i].Method != r.Method {
			t.Fatalf("sent %v, want the recorded %v first", methodsOf(got), want)
		}
		if r.Method != "client.capabilities" && !jsonEqual(t, got[i].Params, r.Params) {
			t.Errorf("%s params %s, recorded %s", r.Method, got[i].Params, r.Params)
		}
	}
}
