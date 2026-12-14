package processes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// Go 서버 하나에서 동시에 열 수 있는 터미널 수
	maxTerminals = 20
	// 연 뒤 이 시간 안에 화면이 출력을 받기 시작하지 않으면 닫는다. (창을 열다 만 경우)
	terminalAttachTimeout = 30 * time.Second
	// 한 번에 받는 입력(키 입력 · 붙여 넣기) 최대 크기
	MaxTerminalInput = 64 << 10

	maxTerminalCols, maxTerminalRows = 1000, 500
)

// Terminal 은 화면에서 연 서버 터미널(SSH 셸) 하나다.
// 설정 저장 시 닫히는 공용 연결과 별개로 자기 SSH 연결을 열고, 닫을 때 같이 닫는다.
// 출력 받기(Stream)가 끝나면(창을 닫거나 탭을 닫으면) 터미널도 닫힌다.
type Terminal struct {
	ID       string
	ServerID string

	client   *ssh.Client
	session  *ssh.Session
	stdin    io.WriteCloser
	output   *io.PipeReader
	attached atomic.Bool
	once     sync.Once
	// 셸이 끝나면(exit) 닫힌다.
	done chan struct{}
}

// OpenTerminal 은 서버에 새 SSH 연결을 열고 cols × rows 크기의 터미널로 로그인 셸을 시작한다.
func (m *Monitor) OpenTerminal(serverID string, cols, rows int) (*Terminal, error) {
	if cols < 1 || rows < 1 || cols > maxTerminalCols || rows > maxTerminalRows {
		return nil, &UserError{http.StatusBadRequest, fmt.Sprintf("터미널 크기가 올바르지 않습니다: %d × %d", cols, rows)}
	}
	server, err := m.findServer(serverID)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	full := len(m.terminals) >= maxTerminals
	m.mu.Unlock()
	if full {
		return nil, &UserError{http.StatusTooManyRequests, fmt.Sprintf("터미널은 동시에 %d개까지 열 수 있습니다. 쓰지 않는 터미널 창을 닫아 주세요", maxTerminals)}
	}

	client, err := m.remote.dial(server)
	if err != nil {
		return nil, err
	}
	// 서버가 갑자기 꺼지면 연결을 끊어 터미널 창에 '연결이 끊겼습니다' 를 보여준다. (공용 연결 목록에는 없으므로 key 는 비운다)
	go m.remote.keepAlive("", client)
	t, err := startShell(client, cols, rows)
	if err != nil {
		client.Close()
		return nil, err
	}
	t.ServerID = serverID

	m.mu.Lock()
	m.terminals[t.ID] = t
	m.mu.Unlock()
	go func() {
		<-t.done
		m.mu.Lock()
		delete(m.terminals, t.ID)
		m.mu.Unlock()
	}()
	time.AfterFunc(terminalAttachTimeout, func() {
		if !t.attached.Load() {
			t.Close()
		}
	})
	return t, nil
}

func startShell(client *ssh.Client, cols, rows int) (*Terminal, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("ssh session: %w", err)
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}
	if err := session.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		session.Close()
		return nil, fmt.Errorf("터미널(pty)을 열지 못했습니다: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		return nil, err
	}
	// 출력은 화면이 읽어 갈 때까지 SSH 흐름 제어로 기다린다. (메모리에 쌓지 않는다)
	output, writer := io.Pipe()
	session.Stdout = writer
	session.Stderr = writer
	if err := session.Shell(); err != nil {
		session.Close()
		return nil, fmt.Errorf("셸을 시작하지 못했습니다: %w", err)
	}

	t := &Terminal{ID: randomID(), client: client, session: session, stdin: stdin, output: output, done: make(chan struct{})}
	go func() {
		session.Wait()
		writer.Close()
		t.Close()
	}()
	return t, nil
}

// Terminal 은 열려 있는 터미널을 찾는다.
func (m *Monitor) Terminal(id string) (*Terminal, error) {
	m.mu.Lock()
	t := m.terminals[id]
	m.mu.Unlock()
	if t == nil {
		return nil, &UserError{http.StatusNotFound, "터미널이 닫혔습니다. 터미널을 다시 열어 주세요"}
	}
	return t, nil
}

// Stream 은 터미널 출력을 w 로 흘려보낸다. 쓸 때마다 flush 를 부른다.
// 셸이 끝나거나 ctx 가 끝나면(창을 닫음) 돌아오며, 그때 터미널도 닫는다. 한 터미널에 한 번만 붙을 수 있다.
func (t *Terminal) Stream(ctx context.Context, w io.Writer, flush func()) error {
	if !t.attached.CompareAndSwap(false, true) {
		return &UserError{http.StatusConflict, "이미 다른 창에서 이 터미널을 보고 있습니다"}
	}
	defer t.Close()
	stop := context.AfterFunc(ctx, t.Close)
	defer stop()

	buf := make([]byte, 32<<10)
	for {
		n, err := t.output.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			flush()
		}
		if err != nil {
			return nil
		}
	}
}

// Input 은 키 입력을 셸로 보낸다.
func (t *Terminal) Input(data []byte) error {
	if _, err := t.stdin.Write(data); err != nil {
		return &UserError{http.StatusGone, "터미널이 닫혔습니다"}
	}
	return nil
}

// Resize 는 화면 크기가 바뀌었음을 서버에 알린다. (vim · top 같은 전체 화면 프로그램이 다시 그린다)
func (t *Terminal) Resize(cols, rows int) error {
	if cols < 1 || rows < 1 || cols > maxTerminalCols || rows > maxTerminalRows {
		return &UserError{http.StatusBadRequest, fmt.Sprintf("터미널 크기가 올바르지 않습니다: %d × %d", cols, rows)}
	}
	if err := t.session.WindowChange(rows, cols); err != nil {
		return &UserError{http.StatusGone, "터미널이 닫혔습니다"}
	}
	return nil
}

// Close 는 셸과 SSH 연결을 닫는다. 여러 번 불러도 된다.
func (t *Terminal) Close() {
	t.once.Do(func() {
		t.session.Close()
		t.client.Close()
		t.output.Close()
		close(t.done)
	})
}

// closeTerminals 는 열린 터미널을 모두 닫는다. (Go 서버 종료 시)
func (m *Monitor) closeTerminals() {
	m.mu.Lock()
	terminals := make([]*Terminal, 0, len(m.terminals))
	for _, t := range m.terminals {
		terminals = append(terminals, t)
	}
	m.mu.Unlock()
	for _, t := range terminals {
		t.Close()
	}
}

func randomID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
