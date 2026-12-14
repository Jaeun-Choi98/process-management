package processes

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// startSSHServer 는 비밀번호로 접속해 명령을 이 컴퓨터의 sh 로 실행하는 테스트용 SSH 서버를 띄운다.
func startSSHServer(t *testing.T, password string) (host string, port int) {
	t.Helper()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
			if string(given) != password {
				return nil, errors.New("wrong password")
			}
			return nil, nil
		},
	}
	config.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for newChannel := range channels {
					channel, requests, err := newChannel.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer channel.Close()
						for req := range requests {
							var payload struct{ Command string }
							switch req.Type {
							case "exec":
								ssh.Unmarshal(req.Payload, &payload)
							case "shell":
								// 터미널: 진짜 pty 없이 sh 가 표준 입력에서 명령을 읽는다.
								payload.Command = "sh"
							case "pty-req", "window-change":
								if req.WantReply {
									req.Reply(true, nil)
								}
								continue
							default:
								req.Reply(false, nil)
								continue
							}
							req.Reply(true, nil)

							cmd := exec.Command("sh", "-c", payload.Command)
							cmd.Stdin, cmd.Stdout, cmd.Stderr = channel, channel, channel.Stderr()
							if req.Type == "shell" {
								// 셸이 끝나면(exit) 입력을 기다리지 않고 채널을 닫는다. (실제 sshd 처럼)
								cmd.Stdin = nil
								stdin, _ := cmd.StdinPipe()
								go func() { io.Copy(stdin, channel); stdin.Close() }()
							}
							status := 0
							if err := cmd.Run(); err != nil {
								status = 1
								var exitErr *exec.ExitError
								if errors.As(err, &exitErr) {
									status = exitErr.ExitCode()
								}
							}
							channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
							return
						}
					}()
				}
			}()
		}
	}()

	addr := listener.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func TestMonitorOverSSH(t *testing.T) {
	host, port := startSSHServer(t, "pw")
	dir := t.TempDir()
	// 테스트용 SSH 서버는 이 프로세스의 환경으로 sh 를 실행한다. 시작 스크립트는 SHELL 의 로그인 셸(-l)로 실행된다.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/sh")

	// 이 테스트만 쓰는 고유한 명령줄로 실행되는 프로세스
	marker := fmt.Sprintf("%d", 30000+time.Now().UnixNano()%10000)
	script := filepath.Join(dir, "start.sh")
	logDir := filepath.Join(dir, "logs")
	os.MkdirAll(filepath.Join(logDir, "old"), 0o755)
	os.WriteFile(filepath.Join(logDir, "old", "app.log"), []byte("old\n"), 0o644)
	os.WriteFile(filepath.Join(logDir, "secret.txt"), []byte("x"), 0o644)
	os.WriteFile(script, []byte("#!/bin/sh\nexec sleep "+marker+"\n"), 0o755)
	os.WriteFile(filepath.Join(logDir, "app.log"), []byte("line1\nline2\nline3\n"), 0o644)
	configDir := filepath.Join(dir, "conf")
	os.MkdirAll(filepath.Join(configDir, "sub"), 0o755)
	os.WriteFile(filepath.Join(configDir, "app.ini"), []byte("[db]\r\nhost=a\r\n"), 0o640)
	os.WriteFile(filepath.Join(configDir, "notes.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(configDir, "euckr.ini"), []byte{0xb0, 0xa1, '\n'}, 0o644)
	t.Cleanup(func() { exec.Command("pkill", "-f", "^sleep "+marker+"$").Run() })

	store := NewStore(filepath.Join(dir, "processes.json"))
	body, _ := json.Marshal(Config{
		Groups: []Group{{Slug: "uw", Name: "의왕"}},
		Servers: []Server{
			{ID: "local", Group: "uw", Host: host, Port: port, User: "ops", Password: "pw"},
			{ID: "wrong-pw", Group: "uw", Host: host, Port: port, User: "ops", Password: "nope"},
		},
		Processes: []Process{{ID: "app", Server: "local", MatchName: "sleep", MatchArgs: marker, LogFiles: []string{logDir + "/*.log", logDir + "/*/*.log"}, IniFiles: []string{configDir + "/*.ini"}, StartScript: script,
			AutoRestart: true},
			// 패턴 없이 시작 스크립트만: 그 폴더(dir) 아래 *.log(5단계) · *.ini(3단계)를 찾는다.
			// 실행 판단 조건이 없으면 중지 · 재시작할 수 없다.
			{ID: "auto", Server: "local", StartScript: script}},
	})
	if _, err := store.Save(body); err != nil {
		t.Fatal(err)
	}
	monitor := NewMonitor(store, filepath.Join(dir, "known_hosts"))
	defer monitor.Close()
	ctx := context.Background()

	pids := func() []Instance {
		t.Helper()
		servers, err := monitor.GroupStatus(ctx, "uw")
		if err != nil {
			t.Fatal(err)
		}
		if servers[0].Error != "" {
			t.Fatalf("server error: %s", servers[0].Error)
		}
		return servers[0].Processes[0].Instances
	}
	waitFor := func(running bool) []Instance {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			monitor.Reset()
			if instances := pids(); (len(instances) > 0) == running {
				return instances
			}
		}
		t.Fatalf("process running=%v not reached", running)
		return nil
	}

	servers, err := monitor.GroupStatus(ctx, "all")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 2 || servers[0].Error != "" || len(servers[0].Processes[0].Instances) != 0 || servers[1].Error == "" {
		t.Fatalf("initial status = %+v", servers)
	}
	if known, _ := os.ReadFile(filepath.Join(dir, "known_hosts")); !strings.Contains(string(known), "ssh-ed25519") {
		t.Errorf("host key not recorded: %q", known)
	}

	if _, err := monitor.GroupStatus(ctx, "nope"); !isStatus(err, http.StatusNotFound) {
		t.Errorf("unknown group: %v", err)
	}

	if message, err := monitor.Control(ctx, "app", "start"); err != nil {
		t.Fatalf("start: %v", err)
	} else {
		t.Log(message)
	}
	first := waitFor(true)

	if _, err := monitor.Control(ctx, "app", "start"); !isStatus(err, http.StatusConflict) {
		t.Errorf("second start: %v", err)
	}

	appLog, appINI := logDir+"/app.log", configDir+"/app.ini"
	if output, err := monitor.Log(ctx, "app", appLog, 2); err != nil || output != "line2\nline3\n" {
		t.Errorf("log = %q, %v", output, err)
	}
	if _, err := monitor.Log(ctx, "app", logDir+"/secret.txt", 2); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("log outside patterns: %v", err)
	}

	// 전체 내려받기: 크기를 먼저 알려주고 그만큼 보낸다. 패턴 밖 파일은 시작하기 전에 거부한다.
	var downloaded bytes.Buffer
	var announced int64 = -1
	err = monitor.DownloadLog(ctx, "app", appLog, func(size int64) io.Writer { announced = size; return &downloaded })
	if err != nil || announced != 18 || downloaded.String() != "line1\nline2\nline3\n" {
		t.Errorf("download = %q (size %d), %v", downloaded.String(), announced, err)
	}
	started := false
	if err := monitor.DownloadLog(ctx, "app", logDir+"/secret.txt", func(int64) io.Writer { started = true; return io.Discard }); !isStatus(err, http.StatusBadRequest) || started {
		t.Errorf("download outside patterns: %v, started %v", err, started)
	}
	if err := monitor.DownloadLog(ctx, "app", logDir+"/missing.log", func(int64) io.Writer { started = true; return io.Discard }); err == nil || started {
		t.Errorf("download missing file: %v, started %v", err, started)
	}
	// 패턴에 맞는 파일만 (폴더 old, secret.txt 는 빠진다)
	if list, err := monitor.Files(ctx, "app", RootLog); err != nil || len(list.Entries) != 2 {
		t.Errorf("files = %+v, %v", list, err)
	} else {
		paths := map[string]bool{list.Entries[0].Path: true, list.Entries[1].Path: true}
		if !paths[appLog] || !paths[logDir+"/old/app.log"] {
			t.Errorf("files = %+v", list.Entries)
		}
	}

	if list, err := monitor.Files(ctx, "auto", RootLog); err != nil || len(list.Entries) != 2 {
		t.Errorf("auto log files = %+v, %v", list, err)
	}
	if list, err := monitor.Files(ctx, "auto", RootINI); err != nil || len(list.Entries) != 2 {
		t.Errorf("auto ini files = %+v, %v", list, err)
	}
	// 시간 안에 다 찾지 못하면(폴더가 너무 넓음) 원인과 할 일을 알려준다.
	expired, cancelExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	_, err = monitor.Files(expired, "auto", RootLog)
	cancelExpired()
	if !isStatus(err, http.StatusGatewayTimeout) || !strings.HasPrefix(err.Error(), ".log 로 끝나는 파일을 찾을 수 없습니다.") || !strings.Contains(err.Error(), "[찾아보기]") {
		t.Errorf("files timeout: %v", err)
	}
	if output, err := monitor.Log(ctx, "auto", appLog, 1); err != nil || output != "line3\n" {
		t.Errorf("auto log = %q, %v", output, err)
	}

	// INI: *.ini 만 보이고, 읽고 쓸 수 있다. (하위 폴더 sub 와 notes.txt 는 빠진다)
	if list, err := monitor.Files(ctx, "app", RootINI); err != nil || len(list.Entries) != 2 {
		t.Errorf("ini files = %+v, %v", list, err)
	}
	ini, err := monitor.ReadINI(ctx, "app", appINI)
	if err != nil || ini.Content != "[db]\r\nhost=a\r\n" {
		t.Fatalf("read ini = %+v, %v", ini, err)
	}
	if _, err := monitor.WriteINI(ctx, "app", appINI, "[db]\r\nhost=b\r\n", ini.Hash); err != nil {
		t.Fatalf("write ini: %v", err)
	}
	written, _ := os.ReadFile(filepath.Join(configDir, "app.ini"))
	backup, _ := os.ReadFile(filepath.Join(configDir, "app.ini.bak"))
	info, _ := os.Stat(filepath.Join(configDir, "app.ini"))
	if string(written) != "[db]\r\nhost=b\r\n" || string(backup) != "[db]\r\nhost=a\r\n" || info.Mode().Perm() != 0o640 {
		t.Errorf("written = %q, backup = %q, mode = %v", written, backup, info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(configDir, "app.ini.pm-new")); !os.IsNotExist(err) {
		t.Errorf("temp file left: %v", err)
	}
	if _, err := monitor.WriteINI(ctx, "app", appINI, "stale", ini.Hash); !isStatus(err, http.StatusConflict) {
		t.Errorf("stale write: %v", err)
	}
	if _, err := monitor.ReadINI(ctx, "app", configDir+"/euckr.ini"); !isStatus(err, http.StatusUnprocessableEntity) {
		t.Errorf("non-utf8: %v", err)
	}
	if _, err := monitor.ReadINI(ctx, "app", configDir+"/notes.txt"); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("non-ini: %v", err)
	}
	if _, err := monitor.ReadINI(ctx, "app", configDir+"/../conf/app.ini"); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("unclean path: %v", err)
	}

	if _, err := monitor.Control(ctx, "app", "restart"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if second := waitFor(true); second[0].PID == first[0].PID {
		t.Errorf("pid not changed after restart: %d", second[0].PID)
	}

	if _, err := monitor.Control(ctx, "app", "stop"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	waitFor(false)
	if message, err := monitor.Control(ctx, "app", "stop"); err != nil || message != "이미 중지되어 있습니다" {
		t.Errorf("second stop: %q, %v", message, err)
	}

	if _, err := monitor.Control(ctx, "app", "delete"); !isStatus(err, http.StatusNotFound) {
		t.Errorf("unknown action: %v", err)
	}

	// 자동 재시작: 화면에서 중지했으면 다시 시작하지 않는다.
	// 자동 재시작 상태와, 같은 조건으로 찾은 실행 여부
	watch := func() (*WatchStatus, bool) {
		t.Helper()
		monitor.Reset()
		servers, _ := monitor.GroupStatus(ctx, "uw")
		return servers[0].Processes[0].Watch, len(servers[0].Processes[0].Instances) > 0
	}
	if _, err := monitor.Control(ctx, "auto", "stop"); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("stop without condition: %v", err)
	}
	monitor.watchOnce(ctx)
	if w, up := watch(); w == nil || up || !w.Paused || w.Restarts != 0 {
		t.Fatalf("paused watch = %+v", w)
	}

	// 화면에서 시작하면 다시 감시하고, 밖에서 죽은 프로세스는 재시작 대기(기본 30초)가 지난 뒤 다시 시작한다.
	if _, err := monitor.Control(ctx, "app", "start"); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(true)
	exec.Command("pkill", "-f", "^sleep "+marker+"$").Run()
	waitFor(false)
	monitor.watchOnce(ctx)
	if w, up := watch(); up || w.Paused || w.Restarts != 0 {
		t.Fatalf("restarted within restartDelay: %+v", w)
	}
	monitor.mu.Lock()
	monitor.watches["app"].lastAttempt = time.Now().Add(-defaultRestartDelay)
	monitor.mu.Unlock()
	monitor.watchOnce(ctx)
	waitFor(true)
	if w, up := watch(); !up || w.Restarts != 1 || w.LastRestartAt == nil || w.LastError != "" {
		t.Fatalf("auto restart = %+v", w)
	}

	// 감시 조건 확인: 저장 전에 지금 맞는 프로세스를 본다.
	if found, err := monitor.WatchTest(ctx, "app", "", "sleep "+marker, ""); err != nil || len(found) != 1 {
		t.Errorf("watch test = %+v, %v", found, err)
	}
	if found, err := monitor.WatchTest(ctx, "app", "java", marker, ""); err != nil || len(found) != 0 {
		t.Errorf("watch test with wrong name = %+v, %v", found, err)
	}
	if found, err := monitor.WatchTest(ctx, "app", "", "", "^sleep "+marker+"$"); err != nil || len(found) != 1 {
		t.Errorf("regex watch test = %+v, %v", found, err)
	}
	for _, bad := range [][3]string{{" ", "", ""}, {"sleep", "", "sleep"}, {"", "", "("}} {
		if _, err := monitor.WatchTest(ctx, "app", bad[0], bad[1], bad[2]); !isStatus(err, http.StatusBadRequest) {
			t.Errorf("watch test %q: %v", bad, err)
		}
	}
}

// 시작 스크립트는 로그인 셸 환경(~/.profile)에서 실행하고, 뜨지 않으면 출력을 오류로 보여주며,
// 자동 재시작은 연달아 maxStartFailures 번 뜨지 않으면 멈춘다. (현장: 환경 변수가 없어 30초마다 헛되이 시작)
func TestStartScriptEnvironmentAndFailure(t *testing.T) {
	host, port := startSSHServer(t, "pw")
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	os.MkdirAll(home, 0o755)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	defer func(previous time.Duration) { startCheckTimeout = previous }(startCheckTimeout)
	startCheckTimeout = time.Second

	marker := fmt.Sprintf("%d", 40000+time.Now().UnixNano()%10000)
	script := filepath.Join(dir, "start.sh")
	os.WriteFile(script, []byte("#!/bin/sh\nif [ -z \"$APP_HOME\" ]; then echo 'APP_HOME is not set'; exit 1; fi\nexec sleep "+marker+"\n"), 0o755)
	t.Cleanup(func() { exec.Command("pkill", "-f", "^sleep "+marker+"$").Run() })

	store := NewStore(filepath.Join(dir, "processes.json"))
	body, _ := json.Marshal(Config{
		Groups:    []Group{{Slug: "uw", Name: "의왕"}},
		Servers:   []Server{{ID: "local", Group: "uw", Host: host, Port: port, User: "ops", Password: "pw"}},
		Processes: []Process{{ID: "app", Server: "local", MatchName: "sleep", MatchArgs: marker, StartScript: script, AutoRestart: true}},
	})
	if _, err := store.Save(body); err != nil {
		t.Fatal(err)
	}
	monitor := NewMonitor(store, filepath.Join(dir, "known_hosts"))
	defer monitor.Close()
	ctx := context.Background()
	status := func() *WatchStatus { return monitor.watchStatus(Process{ID: "app", AutoRestart: true}) }
	watchNow := func() {
		monitor.mu.Lock()
		monitor.watches["app"].lastAttempt = time.Time{}
		monitor.mu.Unlock()
		monitor.watchOnce(ctx)
	}

	// 로그인 환경 없이는 뜨지 않는다: 스크립트 출력이 오류에 담긴다.
	if _, err := monitor.Control(ctx, "app", "start"); err == nil || !strings.Contains(err.Error(), "APP_HOME is not set") {
		t.Fatalf("start without login env: %v", err)
	}
	if log, _ := os.ReadFile(filepath.Join(home, startLogDir, "start-app.log")); !strings.Contains(string(log), "APP_HOME is not set") {
		t.Errorf("start log = %q", log)
	}

	// 자동 재시작: 연달아 뜨지 않으면 멈추고, 멈춘 뒤에는 시작하지 않는다.
	for i := 1; i <= maxStartFailures; i++ {
		watchNow()
		if w := status(); w.Restarts != i || w.Paused != (i == maxStartFailures) || w.GaveUp != (i == maxStartFailures) || !strings.Contains(w.LastError, "APP_HOME") {
			t.Fatalf("watch after %d failures = %+v", i, w)
		}
	}
	watchNow()
	if w := status(); w.Restarts != maxStartFailures {
		t.Errorf("restarted after giving up: %+v", w)
	}

	// ~/.profile 의 환경 변수를 읽어 뜬다. 화면에서 시작하면 자동 재시작도 다시 켜진다.
	os.WriteFile(filepath.Join(home, ".profile"), []byte("export APP_HOME=/opt/app\n"), 0o644)
	if message, err := monitor.Control(ctx, "app", "start"); err != nil || !strings.Contains(message, "시작했습니다 (PID") {
		t.Fatalf("start with login env: %q, %v", message, err)
	}
	if w := status(); w.Paused || w.GaveUp {
		t.Errorf("watch after start = %+v", w)
	}

	// .bashrc 의 '대화형이 아니면 끝' 뒤에 적은 환경 변수도 읽는다. (bash)
	os.Remove(filepath.Join(home, ".profile"))
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte("case $- in *i*) ;; *) return;; esac\nexport APP_HOME=/opt/app\n"), 0o644)
	t.Setenv("SHELL", "/bin/bash")
	if _, err := monitor.Control(ctx, "app", "restart"); err != nil {
		t.Fatalf("restart with .bashrc env: %v", err)
	}

	// 실행 권한이 없으면 바로 알려준다.
	if _, err := monitor.Control(ctx, "app", "stop"); err != nil {
		t.Fatal(err)
	}
	os.Chmod(script, 0o644)
	if _, err := monitor.Control(ctx, "app", "start"); err == nil || !strings.Contains(err.Error(), "실행 권한") {
		t.Errorf("start not executable: %v", err)
	}
}

// freezeProxy 는 addr 로 TCP 를 그대로 전달하다가, freeze 를 부르면 연결을 끊지 않은 채 전달을 멈춘다.
// (서버가 갑자기 꺼지거나 방화벽이 연결을 말없이 버린 경우: 끊겼다는 신호 없이 답만 오지 않는다)
func freezeProxy(t *testing.T, addr string) (port int, freeze func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var frozen atomic.Bool
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); listener.Close() })
	relay := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			for frozen.Load() {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
			if n > 0 {
				dst.Write(buf[:n])
			}
			if err != nil {
				dst.Close()
				return
			}
		}
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", addr)
			if err != nil {
				client.Close()
				continue
			}
			t.Cleanup(func() { client.Close(); server.Close() })
			go relay(server, client)
			go relay(client, server)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, func() { frozen.Store(true) }
}

// 열어 둔 연결의 서버가 갑자기 답하지 않아도 명령 · 상태 조회가 끝없이 기다리지 않는다.
func TestUnresponsiveServerDoesNotHang(t *testing.T) {
	host, sshPort := startSSHServer(t, "pw")
	defer func(s, c, w time.Duration) { sessionTimeout, closeGrace, statusWaitTimeout = s, c, w }(sessionTimeout, closeGrace, statusWaitTimeout)
	sessionTimeout, closeGrace, statusWaitTimeout = time.Second, 500*time.Millisecond, time.Second
	addr := net.JoinHostPort(host, fmt.Sprint(sshPort))
	dir := t.TempDir()
	connect := func(keepAlive time.Duration) (*remote, Server, func()) {
		t.Helper()
		port, freeze := freezeProxy(t, addr)
		r := newRemote(filepath.Join(dir, "known_hosts"))
		r.keepAliveInterval, r.keepAliveTimeout = keepAlive, keepAlive
		t.Cleanup(r.closeAll)
		server := Server{ID: "s", Host: host, Port: port, User: "ops", Password: "pw"}
		if out, err := r.run(context.Background(), server, "echo ok"); err != nil || out != "ok\n" {
			t.Fatalf("first run = %q, %v", out, err)
		}
		return r, server, freeze
	}
	within := func(limit time.Duration, name string, fn func() error) {
		t.Helper()
		start := time.Now()
		err := fn()
		if elapsed := time.Since(start); err == nil || elapsed > limit {
			t.Errorf("%s: err=%v after %s (limit %s)", name, err, elapsed, limit)
		}
	}

	// 1) 새 세션이 열리지 않는다 → sessionTimeout 뒤 연결을 버리고 오류
	r, server, freeze := connect(time.Hour)
	freeze()
	within(3*time.Second, "new session", func() error {
		_, err := r.run(context.Background(), server, "echo hi")
		return err
	})

	// 2) 명령 실행 중에 답이 끊긴다 → 명령 시간 + closeGrace 뒤 연결을 끊고 오류
	r, server, freeze = connect(time.Hour)
	time.AfterFunc(300*time.Millisecond, freeze)
	within(3*time.Second, "running command", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := r.run(ctx, server, "sleep 30")
		return err
	})

	// 3) 쉬고 있는 연결: keepalive 에 답이 없으면 버린다.
	r, _, freeze = connect(300 * time.Millisecond)
	freeze()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r.mu.Lock()
		left := len(r.clients)
		r.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("keepalive did not drop the dead connection")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 4) 상태 조회: 답 없는 서버만 오류로 보여주고, 다른 서버는 그대로 기다리지 않고 돌려준다.
	port, freeze := freezeProxy(t, addr)
	store := NewStore(filepath.Join(dir, "processes.json"))
	body, _ := json.Marshal(Config{
		Groups: []Group{{Slug: "uw", Name: "의왕"}},
		Servers: []Server{
			{ID: "alive", Group: "uw", Host: host, Port: sshPort, User: "ops", Password: "pw"},
			{ID: "dead", Group: "uw", Host: host, Port: port, User: "ops", Password: "pw"},
		},
		Processes: []Process{},
	})
	if _, err := store.Save(body); err != nil {
		t.Fatal(err)
	}
	monitor := NewMonitor(store, filepath.Join(dir, "known_hosts"))
	defer monitor.Close()
	if servers, err := monitor.GroupStatus(context.Background(), "uw"); err != nil || servers[0].Error != "" || servers[1].Error != "" {
		t.Fatalf("status before freeze = %+v, %v", servers, err)
	}
	freeze()
	monitor.mu.Lock()
	monitor.snapshots = map[string]psSnapshot{}
	monitor.mu.Unlock()
	start := time.Now()
	servers, err := monitor.GroupStatus(context.Background(), "uw")
	if err != nil || time.Since(start) > 3*time.Second || servers[0].Error != "" || !strings.Contains(servers[1].Error, "응답이 없습니다") {
		t.Errorf("status after freeze = %+v, %v (%s)", servers, err, time.Since(start))
	}
	// 뒤에서 계속 도는 ps 가 끝나 캐시에 오류를 남길 때까지 기다린다. (시간 설정을 되돌리기 전에)
	monitor.mu.Lock()
	lock := monitor.serverLocks["dead"]
	monitor.mu.Unlock()
	lock.Lock()
	lock.Unlock()
	monitor.mu.Lock()
	snapshot := monitor.snapshots["dead"]
	monitor.mu.Unlock()
	if snapshot.err == nil {
		t.Error("dead server snapshot has no error")
	}
}

func TestHostKeyChangeIsRejected(t *testing.T) {
	r := newRemote(filepath.Join(t.TempDir(), "known_hosts"))
	addr := &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 22}
	newKey := func() ssh.PublicKey {
		public, _, _ := ed25519.GenerateKey(rand.Reader)
		key, _ := ssh.NewPublicKey(public)
		return key
	}

	first := newKey()
	if err := r.checkHostKey("10.0.0.1:22", addr, first); err != nil {
		t.Fatalf("first connect: %v", err)
	}
	if err := r.checkHostKey("10.0.0.1:22", addr, first); err != nil {
		t.Fatalf("same key: %v", err)
	}
	if err := r.checkHostKey("10.0.0.1:22", addr, newKey()); err == nil || !strings.Contains(err.Error(), "다릅니다") {
		t.Fatalf("changed key: %v", err)
	}
}

func isStatus(err error, status int) bool {
	var userErr *UserError
	return errors.As(err, &userErr) && userErr.Status == status
}
