package logs512

import (
	"context"
	"errors"
	"sync"
	"testing"

	logsGrpc "github.com/Maruqes/512SvMan/api/proto/logsserve"
	"google.golang.org/grpc"
)

type fakeStream struct {
	logsGrpc.LogsServe_RecordLogClient
	broken bool
	sent   []string
}

func (s *fakeStream) Send(entry *logsGrpc.Log) error {
	if s.broken {
		return errors.New("EOF")
	}
	s.sent = append(s.sent, entry.Content)
	return nil
}

type fakeClient struct{ streams []*fakeStream }

func (c *fakeClient) RecordLog(context.Context, ...grpc.CallOption) (logsGrpc.LogsServe_RecordLogClient, error) {
	s := &fakeStream{}
	c.streams = append(c.streams, s)
	return s, nil
}

func TestLogMessageReopensBrokenStreamAndSerializesSends(t *testing.T) {
	c := &fakeClient{}
	ready := true
	setClient(c, func() bool { return ready })
	t.Cleanup(func() { setClient(nil, nil) })

	LogMessage(0, "first")
	c.streams[0].broken = true

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			LogMessage(0, "next")
		}()
	}
	wg.Wait()

	if len(c.streams) != 2 || len(c.streams[1].sent) != 20 {
		t.Fatalf("streams = %d, want 2 with 20 entries on the second", len(c.streams))
	}

	// While disconnected, a broken stream must not be reopened: that call blocks.
	ready = false
	c.streams[1].broken = true
	LogMessage(0, "offline")
	if len(c.streams) != 2 {
		t.Fatalf("opened a stream while the connection was not ready")
	}
}
