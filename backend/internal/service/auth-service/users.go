package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

var (
	// 로그인 아이디: 영문 · 숫자 · . _ @ - 3~32자 (대소문자 구분)
	idPattern = regexp.MustCompile(`^[A-Za-z0-9._@-]{3,32}$`)
)

const (
	maxNameRunes      = 30
	minPasswordLength = 8
	// bcrypt 는 72바이트까지만 쓴다.
	maxPasswordBytes = 72
)

// User 는 관리자 화면에 보여주는 사용자다. 아이디는 파일에 되돌릴 수 없게 저장하므로 보여줄 수 없다.
type User struct {
	// 사용자를 가리키는 값 (수정 · 삭제할 때 쓴다)
	Key       string    `json:"key"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// UserChange 는 사용자 수정 내용이다. ID · Password 가 비어 있으면 그대로 둔다.
type UserChange struct {
	Name     string
	ID       string
	Password string
}

// userRecord 는 사용자 파일의 한 줄이다.
//   - 아이디: HMAC-SHA256(키는 코드에 있음) 16진수. 파일만으로는 사전 대입으로 아이디를 알아낼 수 없다.
//   - 비밀번호: bcrypt
type userRecord struct {
	User
	IDHash       string `json:"idHash"`
	PasswordHash string `json:"passwordHash"`
}

type userFile struct {
	Users []userRecord `json:"users"`
}

// users 는 관리자가 추가한 사용자 파일을 읽고 쓴다. 파일을 직접 고쳐도 반영되도록 매번 파일에서 읽는다.
// (잠금은 Auth.mu 가 한다)
type users struct {
	path  string
	idKey []byte
}

func (u *users) hashID(id string) string {
	mac := hmac.New(sha256.New, u.idKey)
	mac.Write([]byte(id))
	return hex.EncodeToString(mac.Sum(nil))
}

func (u *users) load() ([]userRecord, error) {
	if u.path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(u.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file userFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	return file.Users, nil
}

// save 는 임시 파일에 다 쓴 뒤 바꿔 넣는다. (쓰다가 멈춰도 원래 파일이 남는다) 권한은 0600.
func (u *users) save(records []userRecord) error {
	if u.path == "" {
		return &Error{http.StatusServiceUnavailable, "사용자 파일이 설정되지 않았습니다 (env.ini [AUTH] USERS_FILE)"}
	}
	if records == nil {
		records = []userRecord{}
	}
	data, err := json.MarshalIndent(userFile{Users: records}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(u.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(u.path), ".users-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), u.path)
}

func checkID(id string) error {
	if !idPattern.MatchString(id) {
		return &Error{http.StatusBadRequest, "아이디는 영문 · 숫자 · . _ @ - 로 3~32자여야 합니다"}
	}
	return nil
}

func checkName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameRunes {
		return "", &Error{http.StatusBadRequest, "이름은 1~30자여야 합니다"}
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", &Error{http.StatusBadRequest, "이름에 쓸 수 없는 글자가 있습니다"}
	}
	return name, nil
}

func checkPassword(password string) error {
	if len(password) < minPasswordLength || len(password) > maxPasswordBytes {
		return &Error{http.StatusBadRequest, "비밀번호는 8자 이상, 72바이트 이하여야 합니다"}
	}
	return nil
}

func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

// dummyHash 는 없는 아이디로 로그인할 때도 bcrypt 를 한 번 돌려, 걸린 시간으로 아이디가 있는지 알 수 없게 한다.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("process-management-dummy"), bcrypt.DefaultCost)

func publicUsers(records []userRecord) []User {
	list := make([]User, len(records))
	for i, r := range records {
		list[i] = r.User
	}
	return list
}
