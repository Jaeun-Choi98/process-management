package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testIDKey = "test-id-key"

func newAuth(t *testing.T, user, hash string, idle time.Duration) *Auth {
	t.Helper()
	return New(user, hash, filepath.Join(t.TempDir(), "data", "users.json"), testIDKey, idle)
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func TestLogin(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := newAuth(t, "admin", " "+hashOf("pw")+" ", 10*time.Minute)
	a.now = func() time.Time { return now }

	if _, _, err := a.Login("admin", "nope", "1.1.1.1"); status(err) != http.StatusUnauthorized {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := a.Login("root", "pw", "1.1.1.1"); status(err) != http.StatusUnauthorized {
		t.Fatalf("wrong user: %v", err)
	}
	token, session, err := a.Login("admin", "pw", "1.1.1.1")
	if err != nil || len(token) != 64 || !session.Admin || session.Name != adminName {
		t.Fatalf("login = %q, %+v, %v", token, session, err)
	}
	other, _, _ := a.Login("admin", "pw", "1.1.1.1")
	if other == token || !check(a, token) || !check(a, other) || check(a, "") || check(a, "x") {
		t.Fatal("each login must get its own valid token")
	}

	// 요청이 있으면 만료가 늘어나고, idle 동안 없으면 만료된다.
	now = now.Add(9 * time.Minute)
	if !check(a, token) {
		t.Fatal("token expired too early")
	}
	now = now.Add(9 * time.Minute)
	if !check(a, token) || check(a, other) {
		t.Fatal("sliding expiry")
	}
	a.Logout(token)
	if check(a, token) {
		t.Fatal("logout")
	}
}

func check(a *Auth, token string) bool {
	_, ok := a.Check(token)
	return ok
}

func TestLoginLockout(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := newAuth(t, "admin", hashOf("pw"), time.Hour)
	a.now = func() time.Time { return now }

	for i := 0; i < maxFailures; i++ {
		a.Login("admin", "x", "1.1.1.1")
	}
	if _, _, err := a.Login("admin", "pw", "1.1.1.1"); status(err) != http.StatusTooManyRequests {
		t.Fatalf("locked: %v", err)
	}
	if _, _, err := a.Login("admin", "pw", "2.2.2.2"); err != nil {
		t.Fatalf("other ip: %v", err)
	}
	now = now.Add(lockDuration)
	if _, _, err := a.Login("admin", "pw", "1.1.1.1"); err != nil {
		t.Fatalf("after lock: %v", err)
	}
	// 잠금이 풀린 뒤에는 다시 처음부터 센다.
	a.Login("admin", "x", "1.1.1.1")
	if _, _, err := a.Login("admin", "pw", "1.1.1.1"); err != nil {
		t.Fatalf("count reset: %v", err)
	}
}

func TestNotConfigured(t *testing.T) {
	for _, a := range []*Auth{newAuth(t, "", hashOf("pw"), time.Hour), newAuth(t, "admin", "", time.Hour), newAuth(t, "admin", "pw", time.Hour), newAuth(t, "admin", hashOf("pw")[:63]+"z", time.Hour)} {
		if a.Configured() {
			t.Errorf("%+v must not be configured", a)
		}
		if _, _, err := a.Login(a.user, "pw", "1.1.1.1"); status(err) != http.StatusUnauthorized {
			t.Errorf("login without config: %v", err)
		}
	}
	if !newAuth(t, "admin", hashOf("pw"), time.Hour).Configured() {
		t.Error("valid config")
	}
}

func TestTicket(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := newAuth(t, "admin", hashOf("pw"), time.Hour)
	a.now = func() time.Time { return now }

	ticket := a.Ticket()
	if !a.UseTicket(ticket) || a.UseTicket(ticket) || a.UseTicket("") {
		t.Fatal("ticket must be usable once")
	}
	late := a.Ticket()
	now = now.Add(ticketTTL)
	if a.UseTicket(late) {
		t.Fatal("expired ticket")
	}
}

func TestUsers(t *testing.T) {
	a := newAuth(t, "admin", hashOf("pw"), time.Hour)
	file := a.users.path

	// 파일이 없으면 빈 목록
	if list, err := a.ListUsers(); err != nil || len(list) != 0 {
		t.Fatalf("empty list = %+v, %v", list, err)
	}

	kim, err := a.AddUser("kim.ops", " 김운영 ", "secret-pw-1")
	if err != nil || kim.Name != "김운영" || kim.Key == "" {
		t.Fatalf("add = %+v, %v", kim, err)
	}
	// 파일에는 아이디 · 비밀번호가 그대로 없고, 0600 이다.
	data, _ := os.ReadFile(file)
	if strings.Contains(string(data), "kim.ops") || strings.Contains(string(data), "secret-pw-1") || !strings.Contains(string(data), "김운영") {
		t.Errorf("users file must not hold plain id/password: %s", data)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("users file mode = %v, %v", info, err)
	}

	for name, tc := range map[string]struct {
		id, name, password string
		want               int
	}{
		"duplicate id":   {"kim.ops", "다른 이름", "secret-pw-2", http.StatusConflict},
		"duplicate name": {"lee", "김운영", "secret-pw-2", http.StatusConflict},
		"admin id":       {"admin", "관리자2", "secret-pw-2", http.StatusConflict},
		"short id":       {"ab", "이름", "secret-pw-2", http.StatusBadRequest},
		"bad id":         {"kim ops", "이름", "secret-pw-2", http.StatusBadRequest},
		"empty name":     {"lee", "  ", "secret-pw-2", http.StatusBadRequest},
		"long name":      {"lee", strings.Repeat("가", 31), "secret-pw-2", http.StatusBadRequest},
		"short password": {"lee", "이운영", "short", http.StatusBadRequest},
		"long password":  {"lee", "이운영", strings.Repeat("x", 73), http.StatusBadRequest},
	} {
		if _, err := a.AddUser(tc.id, tc.name, tc.password); status(err) != tc.want {
			t.Errorf("%s: %v", name, err)
		}
	}

	// 사용자 로그인: 관리자가 아니다.
	token, session, err := a.Login("kim.ops", "secret-pw-1", "1.1.1.1")
	if err != nil || session.Admin || session.Name != "김운영" {
		t.Fatalf("user login = %+v, %v", session, err)
	}
	if _, _, err := a.Login("kim.ops", "wrong-password", "1.1.1.1"); status(err) != http.StatusUnauthorized {
		t.Errorf("user wrong password: %v", err)
	}
	if _, _, err := a.Login("KIM.OPS", "secret-pw-1", "1.1.1.1"); status(err) != http.StatusUnauthorized {
		t.Errorf("id is case sensitive: %v", err)
	}

	// 이름만 바꾸면 로그인은 그대로, 보이는 이름이 바뀐다.
	if _, err := a.UpdateUser(kim.Key, UserChange{Name: "김팀장"}); err != nil {
		t.Fatal(err)
	}
	if s, ok := a.Check(token); !ok || s.Name != "김팀장" {
		t.Errorf("session after rename = %+v, %v", s, ok)
	}
	// 비밀번호를 바꾸면 그 사용자의 로그인이 끊기고, 새 비밀번호로만 들어온다.
	if _, err := a.UpdateUser(kim.Key, UserChange{Name: "김팀장", Password: "new-secret-pw"}); err != nil {
		t.Fatal(err)
	}
	if check(a, token) {
		t.Error("session must end after password change")
	}
	if _, _, err := a.Login("kim.ops", "secret-pw-1", "2.2.2.2"); err == nil {
		t.Error("old password still works")
	}
	token, _, err = a.Login("kim.ops", "new-secret-pw", "2.2.2.2")
	if err != nil {
		t.Fatalf("new password: %v", err)
	}
	// 아이디를 바꾸면 새 아이디로만 들어온다.
	if _, err := a.UpdateUser(kim.Key, UserChange{Name: "김팀장", ID: "kim2"}); err != nil {
		t.Fatal(err)
	}
	if check(a, token) {
		t.Error("session must end after id change")
	}
	if _, _, err := a.Login("kim2", "new-secret-pw", "3.3.3.3"); err != nil {
		t.Errorf("new id: %v", err)
	}
	if _, _, err := a.Login("kim.ops", "new-secret-pw", "3.3.3.3"); err == nil {
		t.Error("old id still works")
	}

	lee, err := a.AddUser("lee", "이운영", "secret-pw-3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UpdateUser(lee.Key, UserChange{Name: "김팀장"}); status(err) != http.StatusConflict {
		t.Errorf("rename to existing name: %v", err)
	}
	if _, err := a.UpdateUser(lee.Key, UserChange{Name: "이운영", ID: "kim2"}); status(err) != http.StatusConflict {
		t.Errorf("change to existing id: %v", err)
	}
	if _, err := a.UpdateUser("nope", UserChange{Name: "x"}); status(err) != http.StatusNotFound {
		t.Errorf("update missing: %v", err)
	}

	// 지우면 로그인이 끊기고 다시 들어올 수 없다.
	token, _, _ = a.Login("lee", "secret-pw-3", "4.4.4.4")
	if err := a.DeleteUser(lee.Key); err != nil {
		t.Fatal(err)
	}
	if check(a, token) {
		t.Error("session must end after delete")
	}
	if _, _, err := a.Login("lee", "secret-pw-3", "4.4.4.4"); err == nil {
		t.Error("deleted user can log in")
	}
	if err := a.DeleteUser(lee.Key); status(err) != http.StatusNotFound {
		t.Errorf("delete twice: %v", err)
	}
	if list, _ := a.ListUsers(); len(list) != 1 || list[0].Name != "김팀장" {
		t.Errorf("list = %+v", list)
	}

	// 다른 키로 만든 Auth 는 같은 파일의 아이디를 알아보지 못한다. (아이디는 키로 HMAC)
	other := New("admin", hashOf("pw"), file, "other-key", time.Hour)
	if _, _, err := other.Login("kim2", "new-secret-pw", "5.5.5.5"); err == nil {
		t.Error("id must depend on the key")
	}
}
