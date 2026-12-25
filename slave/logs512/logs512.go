package logs512

import (
	"context"
	"errors"
	"fmt"
	stdlog "log"
	"slave/env512"
	"sync"

	logsGrpc "github.com/Maruqes/512SvMan/api/proto/logsserve"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
)

// A gRPC stream does not allow concurrent Send calls, and logs come from every goroutine.
var (
	mu     sync.Mutex
	client logsGrpc.LogsServeClient
	ready  func() bool
	stream logsGrpc.LogsServe_RecordLogClient
)

func LogMessage(urgency int, msg string, fields ...interface{}) {
	content := msg
	if len(fields) > 0 {
		for _, field := range fields {
			content += " " + fmt.Sprint(field)
		}
	}

	if err := send(&logsGrpc.Log{MachineName: env512.MachineName, LogType: int32(urgency), Content: content}); err != nil {
		stdlog.Printf("[logs512] failed to send log (urgency %d): %v -- %s", urgency, err, content)
	}
}

// send reopens a broken stream once: the connection can recover without a slave restart.
func send(entry *logsGrpc.Log) error {
	mu.Lock()
	defer mu.Unlock()

	if client == nil {
		return errors.New("stream not ready")
	}
	var err error
	for range 2 {
		if stream == nil {
			// Opening a stream blocks while the connection is dialing, which would stall every logger.
			if !ready() {
				return errors.New("master connection not ready")
			}
			if stream, err = client.RecordLog(context.Background()); err != nil {
				stream = nil
				return err
			}
		}
		if err = stream.Send(entry); err == nil {
			return nil
		}
		stream = nil
	}
	return err
}

func StartLogs(conn *grpc.ClientConn) {
	setClient(logsGrpc.NewLogsServeClient(conn), func() bool { return conn.GetState() == connectivity.Ready })
}

func setClient(c logsGrpc.LogsServeClient, isReady func() bool) {
	mu.Lock()
	defer mu.Unlock()
	client, ready, stream = c, isReady, nil
}
