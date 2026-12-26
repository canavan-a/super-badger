package station

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"main/opencode"
)

func TestAutoBackground(t *testing.T) {
	const after = 60 * time.Millisecond
	called := `{"sessionID":"SID","assistantMessageID":"m","id":"c1","name":"shell","input":{"command":"make"}}`
	started := `{"sessionID":"SID","assistantMessageID":"m","id":"c1","metadata":{"shellID":"sh_1"}}`
	for _, tc := range []struct {
		name   string
		sid    string
		after  time.Duration
		events [][2]string
		want   int
	}{
		{"runs long", testSession, after, [][2]string{{"called", called}, {"progress", started}, {"progress", started}}, 1},
		{"ends in time", testSession, after, [][2]string{{"called", called}, {"progress", started},
			{"success", `{"sessionID":"SID","assistantMessageID":"m","id":"c1","content":[]}`}}, 0},
		{"waiting for permission", testSession, after, [][2]string{{"called", called}}, 0},
		{"asked for background", testSession, after, [][2]string{
			{"called", `{"sessionID":"SID","assistantMessageID":"m","id":"c1","name":"shell","input":{"command":"make","background":true}}`}, {"progress", started}}, 0},
		{"another tool", testSession, after, [][2]string{
			{"called", `{"sessionID":"SID","assistantMessageID":"m","id":"c1","name":"read","input":{}}`}, {"progress", started}}, 0},
		{"not a station's session", "ses_child", after, [][2]string{{"called", called}, {"progress", started}}, 0},
		{"turned off", testSession, 0, [][2]string{{"called", called}, {"progress", started}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, fake, _ := newTestService(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go svc.RunAutoBackground(ctx, tc.after)
			time.Sleep(20 * time.Millisecond) // let it subscribe
			for _, e := range tc.events {
				var data map[string]any
				if err := json.Unmarshal([]byte(e[1]), &data); err != nil {
					t.Fatal(err)
				}
				data["sessionID"] = tc.sid
				b, _ := json.Marshal(data)
				svc.broker.Dispatch(opencode.Envelope{Type: "session.tool." + e[0], Data: b})
			}
			time.Sleep(4 * after)
			if got := fake.get(func(f *fakeOpencode) any { return len(f.background) }); got != tc.want {
				t.Fatalf("background calls = %v, want %d", got, tc.want)
			}
		})
	}
}
