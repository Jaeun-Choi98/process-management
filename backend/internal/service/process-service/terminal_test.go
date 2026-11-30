package processes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer 는 Stream 이 쓰는 동안 테스트가 읽을 수 있는 버퍼다.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTerminalOverSSH(t *testing.T) {
	host, port := startSSHServer(t, "pw")
	dir := t.TempDir()
	store := NewStore(filepath.Join(dir, "processes.json"))
	body, _ := json.Marshal(Config{
		Groups:    []Group{{Slug: "uw", Name: "의왕"}},
		Servers:   []Server{{ID: "local", Group: "uw", Host: host, Port: port, User: "ops", Password: "pw"}},
		Processes: []Process{},
	})
	if _, err := store.Save(body); err != nil {
		t.Fatal(err)
	}
	monitor := NewMonitor(store, filepath.Join(dir, "known_hosts"))
	defer monitor.Close()

	if _, err := monitor.OpenTerminal("local", 0, 24); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("bad size: %v", err)
	}
	if _, err := monitor.OpenTerminal("nope", 80, 24); !isStatus(err, http.StatusNotFound) {
		t.Errorf("unknown server: %v", err)
	}

	term, err := monitor.OpenTerminal("local", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := monitor.Terminal(term.ID); err != nil || found != term {
		t.Fatalf("lookup = %v, %v", found, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	out := &lockedBuffer{}
	streamed := make(chan error, 1)
	go func() { streamed <- term.Stream(ctx, out, func() {}) }()

	if err := term.Input([]byte("echo hello-$((40+2))\n")); err != nil {
		t.Fatal(err)
	}
	if err := term.Resize(120, 40); err != nil {
		t.Errorf("resize: %v", err)
	}
	waitFor(t, func() bool { return strings.Contains(out.String(), "hello-42") })

	// 한 터미널에는 한 번만 붙을 수 있다.
	if err := term.Stream(ctx, &bytes.Buffer{}, func() {}); !isStatus(err, http.StatusConflict) {
		t.Errorf("second stream: %v", err)
	}

	// 설정 저장 등으로 공용 연결을 닫아도 터미널은 살아 있다.
	monitor.remote.closeAll()
	term.Input([]byte("echo still-$((1+1))\n"))
	waitFor(t, func() bool { return strings.Contains(out.String(), "still-2") })

	// 창을 닫으면(요청 취소) 터미널도 닫히고 목록에서 빠진다.
	cancel()
	if err := <-streamed; err != nil {
		t.Errorf("stream: %v", err)
	}
	waitFor(t, func() bool { _, err := monitor.Terminal(term.ID); return err != nil })
	if err := term.Input([]byte("x")); !isStatus(err, http.StatusGone) {
		t.Errorf("input after close: %v", err)
	}

	// 셸이 끝나면(exit) 출력도 끝난다.
	term2, err := monitor.OpenTerminal("local", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- term2.Stream(context.Background(), &lockedBuffer{}, func() {}) }()
	term2.Input([]byte("exit\n"))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end after exit")
	}
	waitFor(t, func() bool { _, err := monitor.Terminal(term2.ID); return err != nil })
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}
