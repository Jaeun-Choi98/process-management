package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	auth "pjt/internal/service/auth-service"

	"github.com/gin-gonic/gin"
)

func TestRequireAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sum := sha256.Sum256([]byte("pw"))
	a := auth.New("admin", hex.EncodeToString(sum[:]), filepath.Join(t.TempDir(), "users.json"), "key", time.Hour)
	token, _, err := a.Login("admin", "pw", "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddUser("user1", "사용자", "user-password"); err != nil {
		t.Fatal(err)
	}
	userToken, _, err := a.Login("user1", "user-password", "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	ok := func(c *gin.Context) { c.String(http.StatusOK, c.GetString(TokenKey)) }
	router.GET("/a", RequireAuth(a), ok)
	router.GET("/d", RequireTicket(a), ok)
	router.GET("/admin", RequireAuth(a), RequireAdmin(), ok)

	get := func(url, header string) int {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	if get("/a", "") != http.StatusUnauthorized || get("/a", "Bearer x") != http.StatusUnauthorized || get("/a", token) != http.StatusUnauthorized {
		t.Error("missing or bad token must be rejected")
	}
	if get("/a", "Bearer "+token) != http.StatusOK {
		t.Error("valid token rejected")
	}
	if get("/admin", "Bearer "+token) != http.StatusOK || get("/admin", "Bearer "+userToken) != http.StatusForbidden || get("/admin", "") != http.StatusUnauthorized {
		t.Error("admin route must allow only the admin")
	}
	ticket := a.Ticket()
	if get("/d?ticket="+ticket, "") != http.StatusOK || get("/d?ticket="+ticket, "") != http.StatusUnauthorized || get("/d", "Bearer "+token) != http.StatusUnauthorized {
		t.Error("ticket must be single use and required")
	}
}
