package watch

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bpineau/convene/internal/msg"
	"github.com/bpineau/convene/internal/room"
)

func TestWatchStreamsMessagesAndExitsOnClose(t *testing.T) {
	r, err := room.Resolve(room.LocateOpts{
		Workspace: t.TempDir(),
		Dir:       filepath.Join(t.TempDir(), "room"),
	})
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, r, Options{
			FromStart:    true,
			PollInterval: 10 * time.Millisecond,
			Color:        false,
			Out:          &buf,
		})
	}()

	time.Sleep(30 * time.Millisecond)
	sRes, err := r.Start(room.StartOpts{Model: "claude", Topic: "watch test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "hello watch"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Close(sRes.Lead.ID, "all done", false, nil); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watch returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not exit on room close")
	}

	out := buf.String()
	for _, want := range []string{"hello watch", "all done", "[closed]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("watch output missing %q:\n%s", want, out)
		}
	}
}
