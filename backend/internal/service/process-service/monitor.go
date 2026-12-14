package processes

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// 여러 사람이 같은 화면을 보고 있어도 서버마다 ps 는 이 간격에 한 번만 실행한다.
	psCacheTTL = 2 * time.Second
	// 느린 서버(부하가 큰 서버 · 먼 네트워크)도 기다린다.
	commandTimeout = 30 * time.Second
	// 중지(kill) 후 프로세스가 사라지기를 기다리는 최대 시간
	stopWaitTimeout = 10 * time.Second
	// 시작 스크립트 출력(앞부분)을 남기는 곳 (SSH 계정의 홈 아래) · 남기는 최대 크기 · 실패 때 보여줄 줄 수
	startLogDir      = ".process-management"
	startLogMaxBytes = 64 << 10
	startLogLines    = 20
	maxLogLines      = 2000
	// 로그 폴더 목록에 보여줄 최대 항목 수 (최근 수정 순)
	maxLogEntries = 1000
	// 실행 중인 프로세스 목록. 서버에서 실행하는 명령은 이것과 tail, kill, 시작 스크립트뿐이다.
	psArgs    = "ps -eo pid=,pcpu=,pmem=,etime=,args="
	psCommand = "LC_ALL=C " + psArgs
)

// statusWaitTimeout 은 상태 조회가 서버 응답을 기다리는 최대 시간이다. 넘으면 그 서버만 '응답 대기' 오류로 보여준다.
// (ps 는 끝까지 실행해 결과를 캐시에 남긴다) 응답 없는 서버 하나가 화면 전체의 새로고침을 막지 않도록. (테스트에서 줄인다)
var statusWaitTimeout = 10 * time.Second

// startCheckTimeout 은 시작 스크립트를 실행한 뒤 조건에 맞는 프로세스가 보이기를 기다리는 최대 시간이다. (테스트에서 줄인다)
var startCheckTimeout = 5 * time.Second

// UserError 는 화면에 그대로 보여줄 요청 오류. Status 는 HTTP 상태 코드.
type UserError struct {
	Status  int
	Message string
}

func (e *UserError) Error() string { return e.Message }

type Instance struct {
	PID int     `json:"pid"`
	CPU float64 `json:"cpu"`
	Mem float64 `json:"mem"`
	// 실행 시간 ([[dd-]hh:]mm:ss)
	Elapsed string `json:"elapsed"`
	Command string `json:"command"`
}

type ProcessStatus struct {
	ID string `json:"id"`
	// 비어 있으면 실행 중이 아니다.
	Instances []Instance `json:"instances"`
	// 자동 재시작을 켠 경우에만 들어간다.
	Watch *WatchStatus `json:"watch,omitempty"`
}

type ServerStatus struct {
	ID string `json:"id"`
	// SSH 접속 · ps 실행에 실패한 이유. 이때 Processes 는 비어 있다.
	Error     string          `json:"error,omitempty"`
	CheckedAt time.Time       `json:"checkedAt"`
	Processes []ProcessStatus `json:"processes"`
}

type psSnapshot struct {
	at   time.Time
	rows []Instance
	err  error
}

// Monitor 는 설정에 등록한 서버에 SSH 로 접속해 프로세스 상태 · 로그를 확인하고 시작 · 중지한다.
type Monitor struct {
	store  *Store
	remote *remote

	mu sync.Mutex
	// 서버 id → 마지막 ps 결과
	snapshots map[string]psSnapshot
	// 서버 id 별 잠금. 같은 서버의 ps 를 동시에 여러 번 실행하지 않는다.
	serverLocks map[string]*sync.Mutex
	// 시작 · 중지가 진행 중인 프로세스 id
	busy map[string]bool
	// 프로세스 id → 자동 재시작 상태 (Go 서버 메모리에만 있다)
	watches map[string]*watchState
	// 자동 재시작 감시를 멈춘다. (StartWatchdog 전에는 nil)
	stopWatchdog context.CancelFunc
	// 자동 재시작 확인이 진행 중인 서버 id. 응답 없는 서버의 확인이 끝나지 않아도 다른 서버는 계속 확인한다.
	watching map[string]bool
	// 화면에서 연 서버 터미널 (id → 터미널)
	terminals map[string]*Terminal
}

func NewMonitor(store *Store, knownHostsPath string) *Monitor {
	return &Monitor{
		store:       store,
		remote:      newRemote(knownHostsPath),
		snapshots:   map[string]psSnapshot{},
		serverLocks: map[string]*sync.Mutex{},
		busy:        map[string]bool{},
		watches:     map[string]*watchState{},
		watching:    map[string]bool{},
		terminals:   map[string]*Terminal{},
	}
}

// Reset 은 설정이 바뀌었을 때 열어 둔 SSH 연결과 캐시를 버린다.
func (m *Monitor) Reset() {
	m.remote.closeAll()
	m.mu.Lock()
	m.snapshots = map[string]psSnapshot{}
	m.mu.Unlock()
}

func (m *Monitor) Close() {
	if m.stopWatchdog != nil {
		m.stopWatchdog()
	}
	m.closeTerminals()
	m.remote.closeAll()
}

// GroupStatus 는 그룹(slug, "all" 이면 전체)에 속한 서버들의 프로세스 상태를 서버마다 동시에 확인한다.
// 접속에 실패한 서버는 Error 에 이유를 담고, 나머지 서버의 결과는 그대로 돌려준다.
func (m *Monitor) GroupStatus(ctx context.Context, slug string) ([]ServerStatus, error) {
	config, err := m.store.Load()
	if err != nil {
		return nil, err
	}

	found := slug == "all"
	for _, g := range config.Groups {
		found = found || g.Slug == slug
	}
	if !found {
		return nil, &UserError{http.StatusNotFound, fmt.Sprintf("'%s' 그룹이 없습니다", slug)}
	}

	var servers []Server
	for _, s := range config.Servers {
		if slug == "all" || s.Group == slug {
			servers = append(servers, s)
		}
	}

	type indexed struct {
		i      int
		status ServerStatus
	}
	// 늦게 끝난 서버도 막히지 않게 서버 수만큼 담을 수 있게 한다.
	done := make(chan indexed, len(servers))
	for i, server := range servers {
		go func() {
			snapshot := m.ps(ctx, server, false)
			status := ServerStatus{ID: server.ID, CheckedAt: snapshot.at, Processes: []ProcessStatus{}}
			if snapshot.err != nil {
				status.Error = snapshot.err.Error()
			} else {
				for _, p := range config.Processes {
					if p.Server == server.ID {
						status.Processes = append(status.Processes, ProcessStatus{
							ID:        p.ID,
							Instances: findInstances(p, snapshot.rows),
							Watch:     m.watchStatus(p),
						})
					}
				}
			}
			done <- indexed{i, status}
		}()
	}

	result := make([]ServerStatus, len(servers))
	finished := make([]bool, len(servers))
	timer := time.NewTimer(statusWaitTimeout)
	defer timer.Stop()
collect:
	for range servers {
		select {
		case r := <-done:
			result[r.i], finished[r.i] = r.status, true
		case <-timer.C:
			break collect
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	for i, server := range servers {
		if !finished[i] {
			result[i] = ServerStatus{ID: server.ID, CheckedAt: time.Now(), Processes: []ProcessStatus{},
				Error: fmt.Sprintf("%s 넘게 서버 응답이 없습니다 (서버가 꺼졌거나 네트워크가 끊겼을 수 있습니다. 계속 확인 중)", statusWaitTimeout)}
		}
	}
	return result, nil
}

// Control 은 프로세스를 시작(start) · 중지(stop) · 재시작(restart) 하고 결과 문구를 돌려준다.
//   - 중지: ps 로 찾은 PID 에 SIGTERM 을 보내고, 사라질 때까지 최대 10초 기다린다.
//   - 시작: 등록한 시작 스크립트를 스크립트가 있는 폴더에서 nohup 으로 실행한다.
func (m *Monitor) Control(ctx context.Context, processID, action string) (string, error) {
	process, server, err := m.find(processID)
	if err != nil {
		return "", err
	}
	if action != "start" && action != "stop" && action != "restart" {
		return "", &UserError{http.StatusNotFound, fmt.Sprintf("알 수 없는 동작입니다: %s", action)}
	}
	if action != "start" && !process.hasCondition() {
		return "", &UserError{http.StatusBadRequest, "실행 판단 조건이 없어 중지할 프로세스를 찾을 수 없습니다 (조건 창에서 등록하세요)"}
	}
	if action != "stop" && process.StartScript == "" {
		return "", &UserError{http.StatusBadRequest, "시작 스크립트가 등록되지 않았습니다"}
	}

	m.mu.Lock()
	if m.busy[processID] {
		m.mu.Unlock()
		return "", &UserError{http.StatusConflict, "이 프로세스에 다른 작업이 진행 중입니다"}
	}
	m.busy[processID] = true
	// 화면에서 중지하면 다시 시작할 때까지 자동 재시작을 멈춘다. (중지하자마자 감시가 다시 켜지 않도록 먼저 표시)
	// 시작 · 재시작하면 다시 켜고, 프로세스가 뜰 때까지 재시작 대기(restartDelayMs) 동안은 감시가 따로 시작하지 않게 한다.
	if state := m.watch(processID); action == "stop" {
		state.paused, state.gaveUp = true, false
	} else {
		state.paused, state.gaveUp, state.failures, state.lastAttempt = false, false, 0, time.Now()
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.busy, processID)
		m.mu.Unlock()
	}()

	running := func() ([]Instance, error) {
		snapshot := m.ps(ctx, server, true)
		return findInstances(process, snapshot.rows), snapshot.err
	}
	instances, err := running()
	if err != nil {
		return "", err
	}

	if action == "start" && len(instances) > 0 {
		return "", &UserError{http.StatusConflict, fmt.Sprintf("이미 실행 중입니다 (PID %s)", pidList(instances))}
	}

	var messages []string
	if action != "start" && len(instances) > 0 {
		stopCtx, cancel := context.WithTimeout(ctx, commandTimeout)
		_, err := m.remote.run(stopCtx, server, "kill -TERM "+pidList(instances))
		cancel()
		if err != nil {
			return "", fmt.Errorf("중지하지 못했습니다: %w", err)
		}
		for deadline := time.Now().Add(stopWaitTimeout); len(instances) > 0; {
			if time.Now().After(deadline) {
				return "", fmt.Errorf("%s 안에 종료되지 않았습니다 (PID %s)", stopWaitTimeout, pidList(instances))
			}
			time.Sleep(500 * time.Millisecond)
			if instances, err = running(); err != nil {
				return "", err
			}
		}
		messages = append(messages, "중지했습니다")
	} else if action == "stop" {
		return "이미 중지되어 있습니다", nil
	}

	if action != "stop" {
		started, err := m.startAndCheck(ctx, server, process)
		if err != nil {
			return "", err
		}
		if len(started) > 0 {
			messages = append(messages, fmt.Sprintf("시작했습니다 (PID %s)", pidList(started)))
		} else {
			messages = append(messages, "시작 명령을 보냈습니다")
		}
	}
	return strings.Join(messages, " · "), nil
}

// startAndCheck 는 시작 스크립트를 실행하고, 조건이 있으면 조건에 맞는 프로세스가 보일 때까지 최대 startCheckTimeout 기다린다.
// 보이지 않으면 시작 스크립트 출력의 마지막 줄들을 담은 오류를 돌려준다. (환경 변수가 없어 java 를 못 찾는 경우 등)
func (m *Monitor) startAndCheck(ctx context.Context, server Server, process Process) ([]Instance, error) {
	if err := m.runStart(ctx, server, process); err != nil {
		return nil, err
	}
	if !process.hasCondition() {
		return nil, nil
	}
	for deadline := time.Now().Add(startCheckTimeout); ; {
		snapshot := m.ps(ctx, server, true)
		if snapshot.err == nil {
			if instances := findInstances(process, snapshot.rows); len(instances) > 0 {
				return instances, nil
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	logFile := fmt.Sprintf("~/%s/start-%s.log", startLogDir, process.ID)
	message := fmt.Sprintf("시작 스크립트를 실행했지만 %s 안에 조건에 맞는 프로세스가 보이지 않습니다.", startCheckTimeout)
	readCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	output, _ := m.remote.run(readCtx, server, fmt.Sprintf(`tail -n %d "$HOME/%s/start-%s.log" 2>/dev/null; exit 0`, startLogLines, startLogDir, process.ID))
	if output = strings.TrimRight(output, "\n"); output != "" {
		return nil, fmt.Errorf("%s\n스크립트 출력 (%s 마지막 %d줄):\n%s", message, logFile, startLogLines, output)
	}
	return nil, fmt.Errorf("%s\n스크립트 출력은 없습니다. (%s)", message, logFile)
}

// runStart 는 시작 스크립트를 스크립트가 있는 폴더에서 백그라운드로 실행한다. (끝나기를 기다리지 않는다)
//   - SSH 명령 실행은 .bash_profile · .profile · .bashrc 를 읽지 않아 JAVA_HOME · PATH 같은 환경 변수가 없으므로,
//     계정의 셸을 로그인 · 대화형(-li)으로 실행해 터미널에서 로그인해 실행한 것과 같은 환경을 만든다.
//     bash 로그인 셸은 .bashrc 를 직접 읽지 않으므로 한 번 더 읽는다. (.bash_profile 이 이미 읽었으면 두 번 읽는다)
//     대화형이어야 .bashrc 앞의 '대화형이 아니면 끝' 검사를 지난다. 출력에 'no job control in this shell' 한 줄이 남는다.
//   - 출력의 앞부분(startLogMaxBytes)은 ~/.process-management/start-<id>.log 에 남기고 나머지는 버린다.
//     (계속 표준 출력에 쓰는 프로그램이어도 파일이 커지지 않는다)
//   - 출력을 받는 쪽(sh -c ... cat)의 명령줄에는 경로 · 이름을 넣지 않는다. 실행 판단 조건에 잘못 걸리지 않도록.
//   - 모든 출력을 SSH 밖으로 돌려야 세션이 끝난다. HUP 은 무시해 세션이 끝나도 같이 죽지 않게 한다. (nohup 과 같음)
func (m *Monitor) runStart(ctx context.Context, server Server, process Process) error {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	dir, script := path.Dir(process.StartScript), process.StartScript
	command := fmt.Sprintf(`trap '' HUP
cd '%[1]s' || exit 1
[ -f '%[2]s' ] && [ -x '%[2]s' ] || { echo '시작 스크립트가 없거나 실행 권한이 없습니다: %[2]s' >&2; exit 1; }
d="$HOME/%[3]s"
[ -d "$d" ] || mkdir -p -- "$d" || exit 1
"${SHELL:-/bin/sh}" -lic "[ -n \"\$BASH_VERSION\" ] && [ -f ~/.bashrc ] && . ~/.bashrc; cd '%[1]s' && exec '%[2]s'" < /dev/null 2>&1 | PM_LOG="$d/start-%[4]s.log" sh -c 'head -c %[5]d > "$PM_LOG"; exec cat > /dev/null' > /dev/null 2>&1 &`,
		dir, script, startLogDir, process.ID, startLogMaxBytes)
	_, err := m.remote.run(ctx, server, command)

	m.mu.Lock()
	delete(m.snapshots, server.ID) // 다음 상태 조회에서 바로 바뀐 결과가 보이도록
	m.mu.Unlock()
	if err != nil {
		return fmt.Errorf("시작하지 못했습니다: %w", err)
	}
	return nil
}

func (m *Monitor) find(processID string) (Process, Server, error) {
	config, err := m.store.Load()
	if err != nil {
		return Process{}, Server{}, err
	}
	for _, p := range config.Processes {
		if p.ID != processID {
			continue
		}
		for _, s := range config.Servers {
			if s.ID == p.Server {
				// 이후로는 시작 스크립트를 절대 경로로 쓴다.
				p.StartScript = s.scriptPath(p.StartScript)
				return p, s, nil
			}
		}
	}
	return Process{}, Server{}, &UserError{http.StatusNotFound, fmt.Sprintf("'%s' 프로세스가 없습니다", processID)}
}

// ps 는 서버의 프로세스 목록을 돌려준다. fresh 가 아니면 psCacheTTL 안의 결과를 재사용한다.
func (m *Monitor) ps(ctx context.Context, server Server, fresh bool) psSnapshot {
	m.mu.Lock()
	lock := m.serverLocks[server.ID]
	if lock == nil {
		lock = &sync.Mutex{}
		m.serverLocks[server.ID] = lock
	}
	m.mu.Unlock()

	// 같은 서버를 동시에 요청하면 먼저 온 요청이 끝날 때까지 기다렸다가 그 결과를 쓴다.
	lock.Lock()
	defer lock.Unlock()

	m.mu.Lock()
	cached, ok := m.snapshots[server.ID]
	m.mu.Unlock()
	if ok && !fresh && time.Since(cached.at) < psCacheTTL {
		return cached
	}

	// 결과는 같은 서버를 기다리는 다른 요청과 캐시가 함께 쓰므로, 요청한 화면이 취소(새로고침 · 페이지 이동)해도
	// ps 는 끝까지 실행한다. 그러지 않으면 "context canceled" 가 캐시에 남아 다음 조회에 오류로 보인다.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandTimeout)
	defer cancel()
	output, err := m.remote.run(ctx, server, psCommand)
	snapshot := psSnapshot{at: time.Now(), rows: parsePS(output), err: err}

	m.mu.Lock()
	m.snapshots[server.ID] = snapshot
	m.mu.Unlock()
	return snapshot
}

// "  1234  0.5  1.2    01:02:03 java -jar app.jar" 형식의 ps 출력을 읽는다.
var psLine = regexp.MustCompile(`^\s*(\d+)\s+([\d.]+)\s+([\d.]+)\s+(\S+)\s+(.*)$`)

func parsePS(output string) []Instance {
	var rows []Instance
	for _, line := range strings.Split(output, "\n") {
		match := psLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		pid, _ := strconv.Atoi(match[1])
		cpu, _ := strconv.ParseFloat(match[2], 64)
		mem, _ := strconv.ParseFloat(match[3], 64)
		rows = append(rows, Instance{PID: pid, CPU: cpu, Mem: mem, Elapsed: match[4], Command: strings.TrimSpace(match[5])})
	}
	return rows
}

func pidList(instances []Instance) string {
	pids := make([]string, len(instances))
	for i, instance := range instances {
		pids[i] = strconv.Itoa(instance.PID)
	}
	return strings.Join(pids, " ")
}
