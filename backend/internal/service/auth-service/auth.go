package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// 같은 IP 에서 연달아 이만큼 틀리면 lockDuration 동안 로그인을 막는다.
	maxFailures  = 5
	lockDuration = time.Minute
	// 전체 로그 파일 내려받기는 <a href> 로 받아 헤더를 실을 수 없어서, 잠깐 쓰는 1회용 표를 주소에 붙인다.
	ticketTTL = 30 * time.Second
	// 관리자 화면에 보여줄 관리자 이름
	adminName = "관리자"
)

// Error 는 화면에 보여줄 로그인 · 사용자 관리 오류다.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Session 은 로그인한 브라우저 탭 하나다.
type Session struct {
	Name  string `json:"name"`
	Admin bool   `json:"admin"`
	// 사용자 파일의 Key (관리자는 "")
	key  string
	last time.Time
}

type failure struct {
	count int
	until time.Time
}

// Auth 는 로그인과 사용자 관리를 한다.
//   - 관리자: 계정 하나(config.AuthUser · AuthPasswordSHA256)가 코드에 있다. 사용자를 추가 · 수정 · 삭제할 수 있다.
//   - 사용자: 관리자가 추가하고 사용자 파일에 저장한다. 사용자 관리 말고는 관리자와 같은 기능을 쓴다.
//
// 토큰은 메모리에만 두므로 Go 서버를 다시 시작하면 모두 다시 로그인해야 한다.
type Auth struct {
	user string
	// 관리자 비밀번호의 sha256 (16진수 소문자). 비어 있거나 형식이 틀리면 관리자로 로그인할 수 없다.
	hash string
	// 이 시간 동안 요청이 없으면 토큰이 만료된다.
	idle  time.Duration
	users *users

	mu       sync.Mutex
	sessions map[string]*Session  // 토큰 → 세션
	tickets  map[string]time.Time // 1회용 표 → 만료 시각
	failures map[string]*failure  // IP → 연속 실패
	now      func() time.Time

	// 사용자 파일을 읽고 고쳐 쓰는 동안 잡는다. (bcrypt 가 느려서 mu 와 따로 둔다)
	usersMu sync.Mutex
}

// New 는 관리자 계정(user · hash)과 사용자 파일(usersFile, 아이디는 idKey 로 HMAC)로 로그인을 만든다.
func New(user, hash, usersFile, idKey string, idle time.Duration) *Auth {
	return &Auth{
		user:     user,
		hash:     strings.ToLower(strings.TrimSpace(hash)),
		idle:     idle,
		users:    &users{path: usersFile, idKey: []byte(idKey)},
		sessions: map[string]*Session{},
		tickets:  map[string]time.Time{},
		failures: map[string]*failure{},
		now:      time.Now,
	}
}

// Configured 는 관리자 아이디와 sha256 비밀번호가 제대로 들어 있는지 알려준다.
func (a *Auth) Configured() bool {
	if a.user == "" || len(a.hash) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(a.hash)
	return err == nil
}

// Login 은 아이디 · 비밀번호가 맞으면 새 토큰과 세션을 돌려준다. 관리자 계정을 먼저 보고, 아니면 사용자 파일에서 찾는다.
func (a *Auth) Login(user, password, ip string) (string, Session, error) {
	a.mu.Lock()
	now := a.now()
	a.prune(now)
	if f := a.failures[ip]; f != nil && now.Before(f.until) {
		a.mu.Unlock()
		return "", Session{}, &Error{http.StatusTooManyRequests, fmt.Sprintf("로그인을 여러 번 실패했습니다. %d초 뒤에 다시 시도하세요", int(f.until.Sub(now).Seconds())+1)}
	}
	a.mu.Unlock()

	// bcrypt 는 느리므로 잠그지 않고 확인한다.
	session, ok, err := a.verify(user, password)
	if err != nil {
		return "", Session{}, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if !ok {
		f := a.failures[ip]
		if f == nil || !f.until.IsZero() {
			f = &failure{}
			a.failures[ip] = f
		}
		f.count++
		if f.count >= maxFailures {
			f.until = a.now().Add(lockDuration)
		}
		return "", Session{}, &Error{http.StatusUnauthorized, "아이디 또는 비밀번호가 맞지 않습니다"}
	}
	delete(a.failures, ip)
	token := randomToken()
	session.last = a.now()
	a.sessions[token] = &session
	return token, session, nil
}

// verify 는 관리자 계정 또는 사용자 파일에서 아이디 · 비밀번호가 맞는 사용자를 찾는다.
func (a *Auth) verify(user, password string) (Session, bool, error) {
	if a.Configured() && subtle.ConstantTimeCompare([]byte(user), []byte(a.user)) == 1 {
		sum := sha256.Sum256([]byte(password))
		ok := subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(a.hash)) == 1
		return Session{Name: adminName, Admin: true}, ok, nil
	}

	records, err := a.users.load()
	if err != nil {
		return Session{}, false, fmt.Errorf("사용자 파일을 읽지 못했습니다: %w", err)
	}
	idHash := a.users.hashID(user)
	for _, r := range records {
		if subtle.ConstantTimeCompare([]byte(r.IDHash), []byte(idHash)) == 1 {
			ok := bcrypt.CompareHashAndPassword([]byte(r.PasswordHash), []byte(password)) == nil
			return Session{Name: r.Name, key: r.Key}, ok, nil
		}
	}
	// 없는 아이디도 bcrypt 를 한 번 돌린다. (걸린 시간으로 아이디가 있는지 알 수 없게)
	bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
	return Session{}, false, nil
}

// Check 는 토큰이 유효하면 세션을 돌려주고 마지막 사용 시각을 늘린다.
func (a *Auth) Check(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	session, ok := a.sessions[token]
	if !ok {
		return Session{}, false
	}
	if now.Sub(session.last) > a.idle {
		delete(a.sessions, token)
		return Session{}, false
	}
	session.last = now
	return *session, true
}

func (a *Auth) Logout(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, token)
}

// Ticket 은 로그인한 토큰으로 1회용 표를 만든다. (Check 를 통과한 요청에서만 부른다)
func (a *Auth) Ticket() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	ticket := randomToken()
	a.tickets[ticket] = a.now().Add(ticketTTL)
	return ticket
}

// UseTicket 은 표가 유효하면 지우고 true 를 돌려준다. 한 번만 쓸 수 있다.
func (a *Auth) UseTicket(ticket string) bool {
	if ticket == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	until, ok := a.tickets[ticket]
	delete(a.tickets, ticket)
	return ok && a.now().Before(until)
}

// ListUsers 는 관리자가 추가한 사용자 목록이다. (아이디 · 비밀번호는 없다)
func (a *Auth) ListUsers() ([]User, error) {
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	records, err := a.users.load()
	if err != nil {
		return nil, err
	}
	return publicUsers(records), nil
}

// AddUser 는 사용자를 추가한다. 아이디 · 이름이 겹치면 409.
func (a *Auth) AddUser(id, name, password string) (User, error) {
	name, err := checkName(name)
	if err != nil {
		return User{}, err
	}
	if err := a.checkNewID(id); err != nil {
		return User{}, err
	}
	if err := checkPassword(password); err != nil {
		return User{}, err
	}
	passwordHash, err := hashPassword(password)
	if err != nil {
		return User{}, err
	}

	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	records, err := a.users.load()
	if err != nil {
		return User{}, err
	}
	idHash := a.users.hashID(id)
	if err := checkDuplicate(records, "", idHash, name); err != nil {
		return User{}, err
	}
	now := a.now()
	record := userRecord{User: User{Key: randomToken()[:16], Name: name, CreatedAt: now, UpdatedAt: now}, IDHash: idHash, PasswordHash: passwordHash}
	if err := a.users.save(append(records, record)); err != nil {
		return User{}, err
	}
	return record.User, nil
}

// UpdateUser 는 사용자의 이름을 바꾸고, change.ID · Password 가 있으면 그것도 바꾼다.
// 아이디나 비밀번호를 바꾸면 그 사용자의 로그인을 끊는다.
func (a *Auth) UpdateUser(key string, change UserChange) (User, error) {
	name, err := checkName(change.Name)
	if err != nil {
		return User{}, err
	}
	if change.ID != "" {
		if err := a.checkNewID(change.ID); err != nil {
			return User{}, err
		}
	}
	var passwordHash string
	if change.Password != "" {
		if err := checkPassword(change.Password); err != nil {
			return User{}, err
		}
		if passwordHash, err = hashPassword(change.Password); err != nil {
			return User{}, err
		}
	}

	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	records, err := a.users.load()
	if err != nil {
		return User{}, err
	}
	i := findUser(records, key)
	if i < 0 {
		return User{}, &Error{http.StatusNotFound, "사용자가 없습니다. 목록을 다시 불러오세요"}
	}
	idHash := records[i].IDHash
	if change.ID != "" {
		idHash = a.users.hashID(change.ID)
	}
	if err := checkDuplicate(records, key, idHash, name); err != nil {
		return User{}, err
	}
	records[i].Name, records[i].IDHash, records[i].UpdatedAt = name, idHash, a.now()
	if passwordHash != "" {
		records[i].PasswordHash = passwordHash
	}
	if err := a.users.save(records); err != nil {
		return User{}, err
	}

	a.mu.Lock()
	for token, s := range a.sessions {
		if s.key != key {
			continue
		}
		if change.ID != "" || change.Password != "" {
			delete(a.sessions, token)
		} else {
			s.Name = name
		}
	}
	a.mu.Unlock()
	return records[i].User, nil
}

// DeleteUser 는 사용자를 지우고 그 사용자의 로그인을 끊는다.
func (a *Auth) DeleteUser(key string) error {
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	records, err := a.users.load()
	if err != nil {
		return err
	}
	i := findUser(records, key)
	if i < 0 {
		return &Error{http.StatusNotFound, "사용자가 없습니다. 목록을 다시 불러오세요"}
	}
	if err := a.users.save(append(records[:i], records[i+1:]...)); err != nil {
		return err
	}

	a.mu.Lock()
	for token, s := range a.sessions {
		if s.key == key {
			delete(a.sessions, token)
		}
	}
	a.mu.Unlock()
	return nil
}

func (a *Auth) checkNewID(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	if id == a.user {
		return &Error{http.StatusConflict, "관리자 아이디는 쓸 수 없습니다"}
	}
	return nil
}

func findUser(records []userRecord, key string) int {
	for i, r := range records {
		if r.Key == key {
			return i
		}
	}
	return -1
}

// checkDuplicate 는 key 가 아닌 다른 사용자와 아이디 · 이름이 겹치는지 본다.
func checkDuplicate(records []userRecord, key, idHash, name string) error {
	for _, r := range records {
		if r.Key == key {
			continue
		}
		if r.IDHash == idHash {
			return &Error{http.StatusConflict, "이미 있는 아이디입니다"}
		}
		if r.Name == name {
			return &Error{http.StatusConflict, "이미 있는 이름입니다"}
		}
	}
	return nil
}

// prune 은 만료된 토큰 · 표 · 실패 기록을 지운다. 로그인할 때마다 부르므로 따로 도는 작업이 필요 없다.
func (a *Auth) prune(now time.Time) {
	for token, s := range a.sessions {
		if now.Sub(s.last) > a.idle {
			delete(a.sessions, token)
		}
	}
	for ticket, until := range a.tickets {
		if !now.Before(until) {
			delete(a.tickets, ticket)
		}
	}
	for ip, f := range a.failures {
		if !f.until.IsZero() && !now.Before(f.until) {
			delete(a.failures, ip)
		}
	}
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 는 실패하지 않는다. (Go 1.24 부터 실패 시 프로그램을 멈춘다)
		panic(err)
	}
	return hex.EncodeToString(b)
}
