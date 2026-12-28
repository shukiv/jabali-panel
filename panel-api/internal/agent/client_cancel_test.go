package agent_test

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
)

// startSilentAgent accepts, reads the request and never answers.
func startSilentAgent(t *testing.T) *agent.Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s.sock")
	l, err := net.Listen("unix", sock)
	require.NoError(t, err)
	done := make(chan struct{})
	t.Cleanup(func() { close(done); _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = bufio.NewReader(conn).ReadBytes('\n')
				<-done
			}()
		}
	}()
	return agent.NewClient(agent.Config{SocketPath: sock, Timeout: 10 * time.Second})
}

func callCancelledAfter(t *testing.T, ctx context.Context, cancel context.CancelFunc, d time.Duration) (time.Duration, error) {
	t.Helper()
	cli := startSilentAgent(t)
	time.AfterFunc(d, cancel)
	start := time.Now()
	_, err := cli.Call(ctx, "agent.version", nil)
	return time.Since(start), err
}

func TestClient_Call_MarkedCtxCancelEndsTheCall(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(agent.WithCancelOnDone(context.Background()), 5*time.Second)
	defer cancel()
	elapsed, err := callCancelledAfter(t, ctx, cancel, 50*time.Millisecond)
	require.Error(t, err)
	assert.Less(t, elapsed, time.Second)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestClient_Call_UnmarkedCtxIgnoresCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	elapsed, err := callCancelledAfter(t, ctx, cancel, 50*time.Millisecond)
	require.Error(t, err)
	assert.GreaterOrEqual(t, elapsed, 300*time.Millisecond)
	assert.True(t, errors.Is(err, os.ErrDeadlineExceeded), "got %v", err)
}

func TestClient_Call_MarkedCtxDeadlineStaysADeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(agent.WithCancelOnDone(context.Background()), 200*time.Millisecond)
	defer cancel()
	cli := startSilentAgent(t)
	_, err := cli.Call(ctx, "agent.version", nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, os.ErrDeadlineExceeded), "got %v", err)
	assert.False(t, errors.Is(err, context.Canceled))
}
