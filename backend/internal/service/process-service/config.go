package processes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Config 는 화면의 설정에서 편집하는 설정 파일(processes.json)의 구조. 프론트의 frontend/src/types/config.ts 와 맞춘다.
//
//	그룹(groups) ─┬─ 서버(servers, group = 그룹 slug) ─┬─ 프로세스(processes, server = 서버 id)
type Config struct {
	PollIntervalMs int `json:"pollIntervalMs,omitempty"`
	// 자동 재시작 확인 주기(ms). 0 이면 10000
	WatchIntervalMs int `json:"watchIntervalMs,omitempty"`
	// 자동 · 화면에서 시작한 뒤 프로세스가 뜨기를 기다리는 시간(ms). 이 시간 안에는 다시 자동 시작하지 않는다. 0 이면 30000
	RestartDelayMs int `json:"restartDelayMs,omitempty"`
	// 조회 · 저장 전용. 설정 파일 내용의 sha256 으로, 파일에는 쓰지 않는다.
	// 저장할 때 화면이 읽었던 version 을 돌려보내고, 그 사이 파일이 바뀌었으면(감시 창 · 다른 사용자 · 직접 수정) 거부한다.
	Version   string    `json:"version,omitempty"`
	Groups    []Group   `json:"groups"`
	Servers   []Server  `json:"servers"`
	Processes []Process `json:"processes"`
}

type Group struct {
	// URL 경로 (/uw). 소문자 · 숫자 · '-' 만 쓴다.
	Slug string `json:"slug"`
	// 화면 표시 이름 (의왕)
	Name string `json:"name"`
}

type Server struct {
	ID    string `json:"id"`
	Group string `json:"group"`
	Label string `json:"label,omitempty"`
	Host  string `json:"host"`
	// 0 이면 22
	Port int    `json:"port,omitempty"`
	User string `json:"user"`
	// 쓰기 전용. 파일에만 저장하고 조회 API 에는 내려주지 않는다. 저장할 때 비워 두면 기존 비밀번호를 유지한다.
	Password string `json:"password,omitempty"`
	// 조회 전용. 비밀번호가 저장되어 있으면 true. (저장 요청에 들어와도 무시한다)
	HasPassword bool `json:"hasPassword,omitempty"`
	// 기본 폴더 (예: /home/ops/app). 프로세스의 시작 스크립트를 상대 경로(start.sh, bin/start.sh)로 적으면 이 폴더 기준이다.
	// 프로그램 업데이트 창 · 찾아보기도 이 폴더에서 시작한다. (홈 폴더 아래일 때) 비워 두면 /home/<user> (root 는 /root)
	BaseDir string `json:"baseDir,omitempty"`
}

type Process struct {
	ID     string `json:"id"`
	Server string `json:"server"`
	Label  string `json:"label,omitempty"`
	// 실행 판단 조건. ps 에서 이 조건에 맞는 프로세스를 이 항목의 실행 인스턴스로 본다. (match.go)
	// 상태 표시 · 중지 · 자동 재시작이 모두 이 조건 하나를 쓴다. 모니터링 화면의 '조건' 창에서 바꾼다. (Store.UpdateWatch)
	//
	//	이름 · 문자열 방식: matchName(실행 파일 이름, 정확히 같음) · matchArgs(명령줄에 들어 있는 문자열) 중 하나 이상
	//	정규식 방식:       matchRegex(명령줄 전체에 대한 정규식). 이름 · 문자열과 함께 쓸 수 없다.
	//
	// 모두 비어 있으면 상태를 확인하지 않는다. (설정에서 막 추가한 프로세스)
	MatchName  string `json:"matchName,omitempty"`
	MatchArgs  string `json:"matchArgs,omitempty"`
	MatchRegex string `json:"matchRegex,omitempty"`
	// 로그 파일 패턴 (선택). 비워 두면 시작 스크립트 폴더 아래 5단계까지의 *.log 를 찾는다. (EffectivePatterns)
	// 상대 경로(logs/*.log)는 시작 스크립트 폴더 기준, 절대 경로(/var/log/app/*.log)는 그대로 쓴다.
	// 화면에는 이 패턴에 맞는 파일만 보이고, tail 로 끝부분을 읽는다.
	LogFiles []string `json:"logFiles,omitempty"`
	// INI 파일 패턴 (선택). 비워 두면 시작 스크립트 폴더 아래 3단계까지의 *.ini 를 찾는다. 규칙은 LogFiles 와 같다.
	IniFiles []string `json:"iniFiles,omitempty"`
	// 시작 · 재시작 때 실행할 스크립트의 절대 경로 (인자 없이 실행)
	StartScript string `json:"startScript,omitempty"`

	// 자동 재시작. 켜 두면 실행 판단 조건에 맞는 프로세스가 ps 에 없을 때 시작 스크립트를 실행한다. (watchdog.go)
	// 실행 판단 조건과 함께 모니터링 화면에서 바꾼다.
	AutoRestart bool `json:"autoRestart,omitempty"`
}

// baseDir 은 실제로 쓰는 기본 폴더다. 비워 두었으면 SSH 계정의 일반적인 홈 폴더(/home/<user>, root 는 /root)다.
// (실제 홈이 다르면 설정에서 적어야 한다. user 에 경로로 쓸 수 없는 글자가 있으면 Validate 에서 걸린다)
func (s Server) baseDir() string {
	switch {
	case s.BaseDir != "":
		return s.BaseDir
	case s.User == "root":
		return "/root"
	default:
		return "/home/" + s.User
	}
}

// scriptPath 는 시작 스크립트의 절대 경로다. 상대 경로면 기본 폴더 기준으로 바꾼다. (Validate 를 통과한 설정 기준)
func (s Server) scriptPath(script string) string {
	if script == "" || strings.HasPrefix(script, "/") {
		return script
	}
	return s.baseDir() + "/" + script
}

func (s Server) addr() string {
	port := s.Port
	if port == 0 {
		port = 22
	}
	return fmt.Sprintf("%s:%d", s.Host, port)
}

// 원격 명령에 그대로 들어가므로 따옴표 · 공백 · $ 같은 셸 특수문자를 허용하지 않는다.
var (
	slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	hostPattern = regexp.MustCompile(`^[A-Za-z0-9.:-]+$`)
	pathPattern = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	// 기본 폴더 기준 상대 경로 (start.sh, bin/start.sh)
	relativePathPattern = regexp.MustCompile(`^[A-Za-z0-9._-][A-Za-z0-9._/-]*$`)
	// 파일 패턴: 경로 문자에 셸 와일드카드 * ? 만 더 허용한다. (명령에 따옴표 없이 넣어 셸이 펼치게 하므로)
	filePatternChars = regexp.MustCompile(`^/[A-Za-z0-9._/*?-]+$`)
	// 실행 파일 이름 (경로 · 공백 없이)
	matchNamePattern = regexp.MustCompile(`^[^/\s]+$`)
	// 화면 · 서버의 다른 경로와 겹치는 slug
	reservedSlugs = map[string]bool{"all": true, "api": true, "config": true, "static": true, "log-config": true}
)

// Validate 는 저장 전에 설정을 검사하고, 문제를 하나에서 멈추지 않고 모두 모아서 돌려준다.
// 에러는 "servers[2].host: ..." 형식이다. 프론트(frontend/src/utils/schema.ts)도 같은 규칙으로 먼저 검사한다.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.PollIntervalMs != 0 && c.PollIntervalMs < 1000 {
		add("pollIntervalMs: 1000 이상이어야 합니다")
	}
	if c.WatchIntervalMs != 0 && c.WatchIntervalMs < 1000 {
		add("watchIntervalMs: 1000 이상이어야 합니다")
	}
	if c.RestartDelayMs != 0 && c.RestartDelayMs < 1000 {
		add("restartDelayMs: 1000 이상이어야 합니다")
	}
	if c.Groups == nil || c.Servers == nil || c.Processes == nil {
		add("groups, servers, processes: 배열이 필요합니다")
	}

	slugs := map[string]bool{}
	for i, g := range c.Groups {
		at := fmt.Sprintf("groups[%d]", i)
		switch {
		case !slugPattern.MatchString(g.Slug):
			add("%s.slug: 영문 소문자 · 숫자 · '-' 로 써야 합니다", at)
		case reservedSlugs[g.Slug]:
			add("%s.slug: '%s' 는 쓸 수 없습니다", at, g.Slug)
		case slugs[g.Slug]:
			add("%s.slug: '%s' 가 중복됩니다", at, g.Slug)
		}
		slugs[g.Slug] = true
		if g.Name == "" {
			add("%s.name: 비어 있습니다", at)
		}
	}

	serverIDs := map[string]bool{}
	servers := map[string]Server{}
	for i, s := range c.Servers {
		servers[s.ID] = s
		at := fmt.Sprintf("servers[%d]", i)
		switch {
		case s.ID == "":
			add("%s.id: 비어 있습니다", at)
		case serverIDs[s.ID]:
			add("%s.id: '%s' 가 중복됩니다", at, s.ID)
		}
		serverIDs[s.ID] = true
		if !slugs[s.Group] {
			add("%s.group: 등록된 그룹이 아닙니다", at)
		}
		if !hostPattern.MatchString(s.Host) {
			add("%s.host: 호스트 이름이나 IP 가 필요합니다", at)
		}
		if s.Port < 0 || s.Port > 65535 {
			add("%s.port: 1~65535 사이여야 합니다", at)
		}
		if s.User == "" {
			add("%s.user: 비어 있습니다", at)
		}
		if s.Password == "" {
			add("%s.password: 비어 있습니다", at)
		}
		if s.BaseDir != "" && (!pathPattern.MatchString(s.BaseDir) || path.Clean(s.BaseDir) != s.BaseDir) {
			add("%s.baseDir: 영문 · 숫자 · . _ - / 로 된 절대 경로가 필요합니다", at)
		}
	}

	processIDs := map[string]bool{}
	for i, p := range c.Processes {
		at := fmt.Sprintf("processes[%d]", i)
		switch {
		case p.ID == "":
			add("%s.id: 비어 있습니다", at)
		case processIDs[p.ID]:
			add("%s.id: '%s' 가 중복됩니다", at, p.ID)
		}
		processIDs[p.ID] = true
		if !serverIDs[p.Server] {
			add("%s.server: 등록된 서버가 아닙니다", at)
		}
		if p.MatchRegex != "" {
			if _, err := regexp.Compile(p.MatchRegex); err != nil {
				add("%s.matchRegex: 올바른 정규식이 필요합니다", at)
			}
			if p.MatchName != "" || p.MatchArgs != "" {
				add("%s.matchRegex: 정규식은 실행 이름 · 명령줄 문자열과 함께 쓸 수 없습니다", at)
			}
		}
		if p.MatchName != "" && !matchNamePattern.MatchString(p.MatchName) {
			add("%s.matchName: 경로 · 공백 없는 실행 파일 이름이 필요합니다 (예: java)", at)
		}
		// path.Clean 과 다르면 '..', '//' 등이 들어 있는 경로다.
		// '/' 로 시작하지 않으면 서버 기본 폴더 기준 상대 경로이고, 기본 폴더 밖('..')은 가리킬 수 없다.
		script := servers[p.Server].scriptPath(p.StartScript)
		switch {
		case p.StartScript == "":
		case strings.HasPrefix(p.StartScript, "/"):
			if !pathPattern.MatchString(p.StartScript) || path.Clean(p.StartScript) != p.StartScript {
				add("%s.startScript: 영문 · 숫자 · . _ - / 로 된 경로가 필요합니다", at)
			}
		case !relativePathPattern.MatchString(p.StartScript) || path.Clean(p.StartScript) != p.StartScript ||
			p.StartScript == ".." || strings.HasPrefix(p.StartScript, "../"):
			add("%s.startScript: 영문 · 숫자 · . _ - / 로 된 경로가 필요합니다 (기본 폴더 밖 '..' 은 안 됩니다)", at)
		case !pathPattern.MatchString(script) || path.Clean(script) != script:
			add("%s.startScript: 기본 폴더(%s) 기준 경로가 올바르지 않습니다. 서버의 기본 폴더를 적어 주세요 (또는 / 로 시작하는 전체 경로)", at, servers[p.Server].baseDir())
		}
		for field, patterns := range map[string][]string{"logFiles": p.LogFiles, "iniFiles": p.IniFiles} {
			if len(patterns) > maxFilePatterns {
				add("%s.%s: 패턴은 %d개까지 적을 수 있습니다", at, field, maxFilePatterns)
			}
			for _, pattern := range patterns {
				resolved, problem := resolvePattern(script, pattern)
				if problem == "" {
					problem = checkFilePattern(resolved, field == "iniFiles")
				}
				if problem != "" {
					add("%s.%s: %s: %s", at, field, pattern, problem)
				}
			}
		}
		if p.AutoRestart && !p.hasCondition() {
			add("%s.autoRestart: 자동 재시작에는 실행 판단 조건이 필요합니다", at)
		}
		if p.AutoRestart && p.StartScript == "" {
			add("%s.startScript: 자동 재시작에는 시작 스크립트가 필요합니다", at)
		}
	}
	return errors.Join(errs...)
}

// Store 는 설정 파일을 읽고 쓴다. 파일에 SSH 비밀번호가 들어 있으므로 0600 으로 저장한다.
// 파일을 직접 고쳐도 바로 반영되도록 매번 파일에서 읽는다.
type Store struct {
	mu   sync.Mutex
	path string
}

func NewStore(path string) *Store {
	return &Store{path: path}
}

// ErrInvalid 는 저장 요청 본문이 잘못된 경우의 에러. ( 400 으로 응답 )
var ErrInvalid = errors.New("invalid processes config")

// Load 는 비밀번호를 포함한 설정을 돌려준다. 파일이 없으면 빈 설정이다.
func (s *Store) Load() (*Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// load 는 s.mu 를 잡은 상태에서 호출한다.
func (s *Store) load() (*Config, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{Groups: []Group{}, Servers: []Server{}, Processes: []Process{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	migrateLogFile(data, &c)
	migrateMatch(data, &c)
	c.Version = contentHash(string(data))
	return &c, nil
}

const maxFilePatterns = 10

// checkFilePattern 은 로그 · INI 파일 패턴의 문제를 돌려준다. (문제가 없으면 "")
//
//	허용: /opt/app/logs/*.log, /opt/app/logs/*, /opt/app/logs/*/*.log, /opt/app/conf/app.ini
//	거부: /home/*, /*/app.log (앞 두 폴더에 와일드카드), /opt/** , /opt/../etc/*.ini
//
// 앞의 두 폴더는 와일드카드 없이 고정해서 /, /home 같은 넓은 곳을 통째로 훑는 패턴을 막는다.
// * ? 는 / 를 넘지 않으므로(** 금지) 패턴에 적은 깊이까지만 맞는다.
func checkFilePattern(pattern string, ini bool) string {
	if !filePatternChars.MatchString(pattern) || path.Clean(pattern) != pattern {
		return "영문 · 숫자 · . _ - / 와 * ? 로 된 절대 경로가 필요합니다"
	}
	if strings.Contains(pattern, "**") {
		return "** 는 쓸 수 없습니다"
	}
	segments := strings.Split(pattern[1:], "/")
	if len(segments) < 2 || strings.ContainsAny(segments[0]+segments[1], "*?") {
		return "앞의 두 폴더는 와일드카드 없이 적어야 합니다 (예: /opt/app/logs/*.log)"
	}
	if ini && !isINI(segments[len(segments)-1]) {
		return ".ini 로 끝나야 합니다"
	}
	return ""
}

// 패턴을 비워 두었을 때 시작 스크립트 폴더 아래에서 찾는 깊이 (폴더 바로 아래 포함)
// 로그는 날짜 · 종류별 폴더가 겹쳐 있는 경우가 많아 더 깊이 찾는다. (logs/2026/11/19/app.log)
// 로그는 시작 스크립트가 bin/ 등에 있고 로그는 옆 폴더(../logs)에 쌓이는 경우가 많아, 한 단계 위 폴더부터 찾는다.
// (위 폴더가 /home 처럼 너무 얕으면 시작 스크립트 폴더부터)
var defaultPatternDepth = map[string]int{RootLog: 5, RootINI: 3}

// EffectivePatterns 는 실제로 쓰는 로그 · INI 파일 패턴(절대 경로)이다.
//
//	적어 둔 패턴이 있으면: 상대 경로는 시작 스크립트 폴더 기준으로 바꾸고, 절대 경로는 그대로.
//	비워 두었으면: 시작 스크립트 폴더의 *.ext, */*.ext ... (로그 5단계, INI 3단계. 예: /opt/shelter/start.sh → /opt/shelter/*.log ...)
//
// 쓸 수 있는 패턴이 없으면 이유를 함께 돌려준다. (시작 스크립트가 없음, 폴더가 너무 얕음 등)
func (p Process) EffectivePatterns(root string) ([]string, string) {
	explicit, ext := p.LogFiles, ".log"
	if root == RootINI {
		explicit, ext = p.IniFiles, ".ini"
	}
	if len(explicit) == 0 {
		if p.StartScript == "" {
			return nil, "시작 스크립트가 등록되지 않아 " + ext + " 파일을 찾을 폴더가 없습니다 (설정에서 시작 스크립트나 패턴을 적어 주세요)"
		}
		base := path.Dir(p.StartScript)
		build := func(dir string, depth int) []string {
			var patterns []string
			for i, wildcards := 0, ""; i < depth; i, wildcards = i+1, wildcards+"*/" {
				patterns = append(patterns, dir+"/"+wildcards+"*"+ext)
			}
			return patterns
		}
		// 로그: 한 단계 위 폴더에서, 시작 스크립트 폴더 아래도 같은 깊이까지 닿도록 한 단계 더 찾는다.
		if root == RootLog {
			if parent := build(path.Dir(base), defaultPatternDepth[root]+1); checkFilePattern(parent[0], false) == "" {
				return parent, ""
			}
		}
		patterns := build(base, defaultPatternDepth[root])
		// 시작 스크립트가 /opt/start.sh 처럼 얕은 곳에 있으면 /opt 아래 전체를 훑게 되므로 자동으로 찾지 않는다.
		if problem := checkFilePattern(patterns[0], root == RootINI); problem != "" {
			return nil, fmt.Sprintf("시작 스크립트 폴더(%s)가 너무 얕아 자동으로 찾지 않습니다 (설정에서 패턴을 적어 주세요)", base)
		}
		return patterns, ""
	}
	patterns := make([]string, 0, len(explicit))
	for _, pattern := range explicit {
		resolved, problem := resolvePattern(p.StartScript, pattern)
		if problem != "" {
			return nil, problem
		}
		patterns = append(patterns, resolved)
	}
	return patterns, ""
}

// resolvePattern 은 상대 경로 패턴을 시작 스크립트 폴더 기준 절대 경로로 바꾼다. 절대 경로는 그대로 돌려준다.
func resolvePattern(startScript, pattern string) (string, string) {
	if strings.HasPrefix(pattern, "/") {
		return pattern, ""
	}
	if startScript == "" {
		return "", "상대 경로는 시작 스크립트 폴더 기준이므로 시작 스크립트가 필요합니다"
	}
	if pattern == "" || path.Clean(pattern) != pattern || pattern == ".." || strings.HasPrefix(pattern, "../") {
		return "", "시작 스크립트 폴더 밖을 가리키거나 올바르지 않은 경로입니다"
	}
	return path.Dir(startScript) + "/" + pattern, ""
}

// matchesAny 는 file 이 패턴 중 하나에 맞는지다. (* ? 는 / 를 넘지 않는다. 셸 glob 과 같다)
func matchesAny(patterns []string, file string) bool {
	for _, pattern := range patterns {
		if ok, _ := path.Match(pattern, file); ok {
			return true
		}
	}
	return false
}

// logDirPatterns 는 로그 폴더 하나를 패턴으로 바꾼다. 그 폴더와 아래 두 단계 폴더의 *.log (logs/2026/11/app.log 까지)
// 화면에서 로그 폴더를 [찾아보기]로 고를 때도 같은 규칙이다. (frontend utils/schema.ts logDirPatterns)
func logDirPatterns(dir string) []string {
	return []string{dir + "/*.log", dir + "/*/*.log", dir + "/*/*/*.log"}
}

// migrateLogFile 은 예전 설정을 파일 패턴으로 바꿔 읽는다. 다음에 저장하면 패턴으로 저장된다.
//
//	logFile: /a/b/app.log  → logFiles: [/a/b/app.log]
//	logDir:  /a/logs       → logFiles: [/a/logs/*.log, /a/logs/*/*.log, /a/logs/*/*/*.log]   (logDirPatterns)
//	configDir: /a/conf     → iniFiles: [/a/conf/*.ini, /a/conf/*/*.ini]
func migrateLogFile(data []byte, c *Config) {
	var legacy struct {
		Processes []struct {
			LogFile   string `json:"logFile"`
			LogDir    string `json:"logDir"`
			ConfigDir string `json:"configDir"`
		} `json:"processes"`
	}
	if json.Unmarshal(data, &legacy) != nil || len(legacy.Processes) != len(c.Processes) {
		return
	}
	for i, old := range legacy.Processes {
		p := &c.Processes[i]
		if len(p.LogFiles) == 0 {
			switch {
			case old.LogDir != "":
				p.LogFiles = logDirPatterns(old.LogDir)
			case old.LogFile != "":
				p.LogFiles = []string{old.LogFile}
			}
		}
		if len(p.IniFiles) == 0 && old.ConfigDir != "" {
			p.IniFiles = []string{old.ConfigDir + "/*.ini", old.ConfigDir + "/*/*.ini"}
		}
	}
}

// Public 은 화면에 내려줄 설정이다. 비밀번호를 지우고 저장 여부(hasPassword)만 알려준다.
func Public(c *Config) *Config {
	out := *c
	out.Servers = make([]Server, len(c.Servers))
	for i, server := range c.Servers {
		server.HasPassword = server.Password != ""
		server.Password = ""
		out.Servers[i] = server
	}
	return &out
}

// Save 는 body 를 검사한 뒤 저장하고, 저장한 설정(비밀번호 포함)을 돌려준다.
//
// 비밀번호를 비워 둔 서버는 기존 비밀번호를 유지한다. 단, 접속 대상(host · port · user)이 바뀌었으면 유지하지 않는다.
// (화면에 접근한 사람이 host 만 바꿔서 저장된 비밀번호를 다른 서버로 보내게 할 수 없도록)
func (s *Store) Save(body []byte) (*Config, error) {
	var next Config
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.load()
	if err != nil {
		return nil, err
	}
	// 설정 창을 연 뒤 다른 곳에서 설정이 바뀌었으면 덮어쓰지 않는다. (바뀐 내용이 사라지지 않도록)
	if next.Version != current.Version {
		return nil, &UserError{http.StatusConflict, "설정 창을 연 뒤 다른 곳(감시 창, 다른 사용자, 파일 직접 수정)에서 설정이 바뀌었습니다"}
	}
	saved := map[string]Server{}
	for _, server := range current.Servers {
		saved[server.ID] = server
	}
	for i, server := range next.Servers {
		old, ok := saved[server.ID]
		if server.Password == "" && ok && old.addr() == server.addr() && old.User == server.User {
			next.Servers[i].Password = old.Password
		}
		next.Servers[i].HasPassword = false
	}

	if err := next.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := s.write(&next); err != nil {
		return nil, err
	}
	return &next, nil
}

// WatchUpdate 는 모니터링 화면의 '조건' 창에서 바꾸는 프로세스 하나의 실행 판단 조건과 자동 재시작이다.
type WatchUpdate struct {
	AutoRestart bool   `json:"autoRestart"`
	MatchName   string `json:"matchName"`
	MatchArgs   string `json:"matchArgs"`
	MatchRegex  string `json:"matchRegex"`
}

// UpdateWatch 는 프로세스 하나의 실행 판단 조건 · 자동 재시작만 바꿔 저장하고, 저장한 설정(비밀번호 포함)을 돌려준다.
func (s *Store) UpdateWatch(processID string, update WatchUpdate) (*Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	config, err := s.load()
	if err != nil {
		return nil, err
	}
	index := -1
	for i, p := range config.Processes {
		if p.ID == processID {
			index = i
		}
	}
	if index < 0 {
		return nil, &UserError{http.StatusNotFound, fmt.Sprintf("'%s' 프로세스가 없습니다", processID)}
	}
	p := &config.Processes[index]
	p.AutoRestart = update.AutoRestart
	p.MatchName, p.MatchArgs, p.MatchRegex = strings.TrimSpace(update.MatchName), strings.TrimSpace(update.MatchArgs), strings.TrimSpace(update.MatchRegex)

	// 이 프로세스의 문제만 "processes[3]." 을 떼고 알려준다. (다른 항목의 문제는 설정 화면에서 고칠 일이므로 막지 않는다)
	if err := config.Validate(); err != nil {
		prefix := fmt.Sprintf("processes[%d].", index)
		var mine []string
		for _, line := range strings.Split(err.Error(), "\n") {
			if strings.HasPrefix(line, prefix) {
				mine = append(mine, strings.TrimPrefix(line, prefix))
			}
		}
		if len(mine) > 0 {
			return nil, &UserError{http.StatusBadRequest, strings.Join(mine, "\n")}
		}
	}
	if err := s.write(config); err != nil {
		return nil, err
	}
	return config, nil
}

// write 는 s.mu 를 잡은 상태에서 호출한다. 저장한 뒤 c.Version 을 새 내용의 version 으로 바꾼다.
func (s *Store) write(c *Config) error {
	c.Version = ""
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := writeFileAtomic(s.path, data); err != nil {
		return err
	}
	c.Version = contentHash(string(data))
	return nil
}

// writeFileAtomic 은 쓰는 도중 실패해도 기존 파일이 깨지지 않도록 임시 파일(0600)에 쓴 뒤 바꿔치기한다.
func writeFileAtomic(target string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".processes-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // rename 에 성공하면 이미 없으므로 무시된다.

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// AddProcess 는 프로세스 하나를 설정 끝에 더한다. (프로그램 설치)
// id 는 p.ID 를 바탕으로 겹치지 않게 정한다. (app, app-2, app-3 ...) dryRun 이면 검사만 하고 저장하지 않는다.
// 다른 항목의 문제는 막지 않고, 이 프로세스의 문제만 알려준다.
func (s *Store) AddProcess(p Process, dryRun bool) (*Config, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	config, err := s.load()
	if err != nil {
		return nil, "", err
	}
	used := map[string]bool{}
	for _, existing := range config.Processes {
		used[existing.ID] = true
	}
	id := p.ID
	for n := 2; used[id]; n++ {
		id = fmt.Sprintf("%s-%d", p.ID, n)
	}
	p.ID = id
	config.Processes = append(config.Processes, p)

	if err := config.Validate(); err != nil {
		prefix := fmt.Sprintf("processes[%d].", len(config.Processes)-1)
		var mine []string
		for _, line := range strings.Split(err.Error(), "\n") {
			if strings.HasPrefix(line, prefix) {
				mine = append(mine, strings.TrimPrefix(line, prefix))
			}
		}
		if len(mine) > 0 {
			return nil, "", &UserError{http.StatusBadRequest, strings.Join(mine, "\n")}
		}
	}
	if dryRun {
		return config, id, nil
	}
	if err := s.write(config); err != nil {
		return nil, "", err
	}
	return config, id, nil
}
