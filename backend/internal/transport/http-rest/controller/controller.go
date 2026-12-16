package controller

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"

	auth "pjt/internal/service/auth-service"
	processes "pjt/internal/service/process-service"
	"pjt/internal/transport/http-rest/middleware"
	"pjt/internal/transport/http-rest/request"

	"github.com/Jaeun-Choi98/modules/logger"
	"github.com/gin-gonic/gin"
)

// Controller 는 REST API 경로를 등록하고 요청을 서비스(process-service)로 넘긴다.
type Controller struct {
	store   *processes.Store
	monitor *processes.Monitor
	uploads *processes.Uploads
	auth    *auth.Auth
}

func NewController(store *processes.Store, monitor *processes.Monitor, uploads *processes.Uploads, a *auth.Auth) *Controller {
	return &Controller{store: store, monitor: monitor, uploads: uploads, auth: a}
}

// RoutePath 는 API 를 등록한다. API 는 /api 아래에 두고, 매칭되지 않은 경로는 rest 의 NoRoute(SPA 핸들러)가 처리한다.
func (ctl *Controller) RoutePath(router *gin.Engine) {
	store, monitor, uploads, a := ctl.store, ctl.monitor, ctl.uploads, ctl.auth

	public := router.Group("/api")
	public.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	// 로그인 ( 관리자는 config 패키지 상수, 사용자는 사용자 파일 ). 아래 API 는 모두 로그인한 토큰이 있어야 한다.
	public.POST("/login", requireJSON, handleLogin(a))
	// 전체 로그 내려받기는 링크로 받으므로 토큰 대신 1회용 표(POST /api/download-ticket)로 확인한다.
	public.GET("/processes/:id/log/download", middleware.RequireTicket(a), handleDownloadLog(monitor))

	api := router.Group("/api", middleware.RequireAuth(a))
	api.POST("/logout", handleLogout(a))
	api.GET("/me", handleMe)
	api.POST("/download-ticket", handleDownloadTicket(a))

	// 사용자 관리: 관리자만
	users := api.Group("/users", middleware.RequireAdmin())
	users.GET("", handleListUsers(a))
	users.POST("", requireJSON, handleAddUser(a))
	users.PUT("/:key", requireJSON, handleUpdateUser(a))
	users.DELETE("/:key", handleDeleteUser(a))

	// 로그 레벨 조회 및 실행 중 변경 ( 재기동 시 env.ini 값으로 복귀 )
	// ex) curl 'host/log-config?level=debug'
	router.GET("/log-config", handleLogConfig)

	// 그룹 · 서버 · 프로세스 설정, SSH 로 확인한 프로세스 상태 · 로그, 프로세스 제어
	api.GET("/config", handleGetConfig(store))
	api.PUT("/config", requireJSON, handlePutConfig(store, monitor))
	api.GET("/status", handleStatus(monitor))
	api.GET("/processes/:id/files", handleFiles(monitor))
	api.GET("/processes/:id/log", handleLog(monitor))
	api.GET("/processes/:id/ini", handleReadINI(monitor))
	api.PUT("/processes/:id/ini", requireJSON, handleWriteINI(monitor))
	api.PUT("/processes/:id/watch", requireJSON, handleUpdateWatch(store, monitor))
	api.GET("/processes/:id/watch-test", handleWatchTest(monitor))
	api.POST("/processes/:id/:action", requireJSON, handleControl(monitor))

	// 프로그램 업데이트: 서버의 폴더 · 파일 둘러보기와 바꾸기
	api.GET("/servers/:id/browse", handleBrowse(monitor))
	api.GET("/servers/:id/ps", handleRunningProcesses(monitor))
	// 버전: 대상 옆 versions 폴더의 이전 버전 목록, 특정 버전으로 바꾸기
	api.GET("/servers/:id/versions", handleListVersions(monitor))
	api.POST("/servers/:id/switch-version", requireJSON, handleSwitchVersion(monitor))
	api.POST("/servers/:id/update", requireTar, handleUpdate(monitor))
	api.POST("/servers/:id/install", requireTar, handleInstall(monitor))
	// 압축 파일(zip · tar.gz)로 설치 · 업데이트: 먼저 받아 두고(목록 확인) 그것으로 설치 · 업데이트한다.
	api.POST("/uploads", requireContentType("application/octet-stream"), handleSaveUpload(uploads))
	api.DELETE("/uploads/:id", handleDeleteUpload(uploads))
	api.POST("/servers/:id/install-upload", requireJSON, handleInstallUpload(monitor, uploads))
	api.POST("/servers/:id/update-upload", requireJSON, handleUpdateUpload(monitor, uploads))

	// 서버 터미널: 열기 → 출력 받기(창을 닫을 때까지) · 입력 보내기 · 크기 바꾸기 → 닫기
	api.POST("/servers/:id/terminal", requireJSON, handleOpenTerminal(monitor))
	api.GET("/terminals/:tid/output", handleTerminalOutput(monitor))
	api.POST("/terminals/:tid/input", requireContentType("application/octet-stream"), handleTerminalInput(monitor))
	api.POST("/terminals/:tid/resize", requireJSON, handleTerminalResize(monitor))
	api.DELETE("/terminals/:tid", handleCloseTerminal(monitor))
}

// handleLogConfig 는 현재 로그 레벨을 돌려준다. 쿼리를 주면 레벨을 바꾼 뒤 돌려준다.
//
//	GET /log-config                조회
//	GET /log-config?level=debug    레벨 변경 (debug/info/warn/error)
func handleLogConfig(c *gin.Context) {
	if levelStr, ok := c.GetQuery("level"); ok {
		level, err := logger.ParseLevel(levelStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		logger.SetLevel(level)
		logger.Warnf("[REST] log level changed: %s, remote: %s", level, c.ClientIP())
	}
	c.JSON(http.StatusOK, gin.H{"level": logger.GetLevel().String()})
}

// 설정 저장 요청 본문 최대 크기
const maxConfigBodyBytes = 1 << 20

// requireJSON 은 상태를 바꾸는 요청(PUT · POST)에 Content-Type: application/json 을 요구한다.
// 다른 사이트의 <form> 은 이 헤더로 요청을 보낼 수 없으므로, 다른 사이트를 통해 몰래 프로세스를 중지시키는 요청(CSRF)을 막는다.
func requireJSON(c *gin.Context) {
	if c.ContentType() != "application/json" {
		c.AbortWithStatusJSON(http.StatusUnsupportedMediaType, gin.H{"error": "Content-Type: application/json 이 필요합니다"})
		return
	}
	c.Next()
}

// requireTar 는 업데이트 요청에 Content-Type: application/x-tar 를 요구한다.
// requireJSON 과 같은 이유(다른 사이트의 <form> 은 이 헤더로 보낼 수 없다)로 CSRF 를 막는다.
var requireTar = requireContentType("application/x-tar")

func requireContentType(contentType string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.ContentType() != contentType {
			c.AbortWithStatusJSON(http.StatusUnsupportedMediaType, gin.H{"error": "Content-Type: " + contentType + " 이(가) 필요합니다"})
			return
		}
		c.Next()
	}
}

// POST /api/login {user, password} → {token, name, admin}
// 로그에는 아이디를 남기지 않는다. (사용자 파일에 아이디를 되돌릴 수 없게 저장하므로)
func handleLogin(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req request.Login
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "아이디와 비밀번호를 입력하세요"})
			return
		}
		token, session, err := a.Login(req.User, req.Password, c.ClientIP())
		if err != nil {
			logger.Warnf("[REST] login failed, remote: %s, err: %v", c.ClientIP(), err)
			respondAuthError(c, err)
			return
		}
		logger.Infof("[REST] login: %s (admin: %v), remote: %s", session.Name, session.Admin, c.ClientIP())
		c.JSON(http.StatusOK, gin.H{"token": token, "name": session.Name, "admin": session.Admin})
	}
}

// GET /api/me → {name, admin}: 이 탭에 로그인한 사용자 ( 새로고침해도 화면이 관리자인지 알 수 있게 )
func handleMe(c *gin.Context) {
	session, _ := c.Value(middleware.SessionKey).(auth.Session)
	c.JSON(http.StatusOK, session)
}

// GET /api/users → [{key, name, createdAt, updatedAt}]: 관리자가 추가한 사용자 ( 아이디 · 비밀번호는 저장하지 않으므로 없다 )
func handleListUsers(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		list, err := a.ListUsers()
		if err != nil {
			respondAuthError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, list)
	}
}

// POST /api/users {id, name, password} → 추가한 사용자
func handleAddUser(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body request.UserCreate
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "아이디 · 이름 · 비밀번호를 입력하세요"})
			return
		}
		user, err := a.AddUser(body.ID, body.Name, body.Password)
		if err != nil {
			respondAuthError(c, err)
			return
		}
		logger.Warnf("[REST] user added: %s (%s), remote: %s", user.Name, user.Key, c.ClientIP())
		c.JSON(http.StatusOK, user)
	}
}

// PUT /api/users/:key {name, id?, password?} → 바꾼 사용자. id · password 가 비어 있으면 그대로 둔다.
func handleUpdateUser(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body request.UserUpdate
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "이름을 입력하세요"})
			return
		}
		user, err := a.UpdateUser(c.Param("key"), auth.UserChange{Name: body.Name, ID: body.ID, Password: body.Password})
		if err != nil {
			respondAuthError(c, err)
			return
		}
		logger.Warnf("[REST] user updated: %s (%s, id changed: %v, password changed: %v), remote: %s", user.Name, user.Key, body.ID != "", body.Password != "", c.ClientIP())
		c.JSON(http.StatusOK, user)
	}
}

// DELETE /api/users/:key: 사용자를 지우고 그 사용자의 로그인을 끊는다.
func handleDeleteUser(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := a.DeleteUser(c.Param("key")); err != nil {
			respondAuthError(c, err)
			return
		}
		logger.Warnf("[REST] user deleted: %s, remote: %s", c.Param("key"), c.ClientIP())
		c.Status(http.StatusNoContent)
	}
}

// respondAuthError 는 화면에 보여줄 오류(auth.Error)는 그 상태 코드로, 파일 읽기 · 쓰기 실패 등은 500 으로 응답한다.
func respondAuthError(c *gin.Context, err error) {
	var authErr *auth.Error
	if errors.As(err, &authErr) {
		c.JSON(authErr.Status, gin.H{"error": authErr.Message})
		return
	}
	logger.Errorf("[REST] auth: %v", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "사용자 파일을 처리하지 못했습니다: " + err.Error()})
}

// POST /api/logout: 이 탭의 토큰을 지운다.
func handleLogout(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		a.Logout(c.GetString(middleware.TokenKey))
		c.Status(http.StatusNoContent)
	}
}

// POST /api/download-ticket → {ticket}: 30초 안에 한 번 쓸 수 있는 내려받기 표
func handleDownloadTicket(a *auth.Auth) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ticket": a.Ticket()})
	}
}

// respondError 는 화면에 보여줄 오류(UserError)는 그 상태 코드로, SSH 실패 등은 502 로 응답한다.
func respondError(c *gin.Context, err error) {
	var userErr *processes.UserError
	if errors.As(err, &userErr) {
		c.JSON(userErr.Status, gin.H{"error": userErr.Message})
		return
	}
	c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
}

// GET /api/config: 설정 조회 ( 비밀번호 대신 hasPassword )
func handleGetConfig(store *processes.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		config, err := store.Load()
		if err != nil {
			logger.Errorf("[REST] failed to load processes config, err: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "설정 파일을 읽지 못했습니다"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, processes.Public(config))
	}
}

// PUT /api/config: 설정 전체 교체
func handlePutConfig(store *processes.Store, monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxConfigBodyBytes))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "요청 본문이 너무 큽니다"})
			return
		}

		config, err := store.Save(body)
		var userErr *processes.UserError
		switch {
		case errors.Is(err, processes.ErrInvalid):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		case errors.As(err, &userErr): // 409: 설정 창을 연 뒤 다른 곳에서 바뀜
			respondError(c, err)
			return
		case err != nil:
			logger.Errorf("[REST] failed to save processes config, err: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "설정 파일을 저장하지 못했습니다"})
			return
		}

		monitor.Reset()
		logger.Warnf("[REST] processes config saved, remote: %s", c.ClientIP())
		c.JSON(http.StatusOK, processes.Public(config))
	}
}

// GET /api/status?group=uw : 그룹(all 이면 전체)의 서버별 프로세스 상태
func handleStatus(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		servers, err := monitor.GroupStatus(c.Request.Context(), c.DefaultQuery("group", "all"))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"servers": servers})
	}
}

// GET /api/processes/:id/files?root=log|ini : 로그 · INI 파일 패턴에 맞는 파일 목록 ( 최근 수정 순 )
func handleFiles(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		list, err := monitor.Files(c.Request.Context(), c.Param("id"), c.DefaultQuery("root", processes.RootLog))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, list)
	}
}

// GET /api/processes/:id/log?path=/opt/app/logs/app.log&lines=200 : 로그 파일 패턴에 맞는 파일의 끝부분
func handleLog(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		lines, _ := strconv.Atoi(c.DefaultQuery("lines", "200"))
		output, err := monitor.Log(c.Request.Context(), c.Param("id"), c.Query("path"), lines)
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"output": output})
	}
}

// GET /api/processes/:id/log/download?path=/opt/app/logs/app.log : 로그 파일 전체 내려받기 ( 첨부 파일로 응답 )
func handleDownloadLog(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, file := c.Param("id"), c.Query("path")
		started := false
		err := monitor.DownloadLog(c.Request.Context(), id, file, func(size int64) io.Writer {
			started = true
			c.Header("Content-Type", "application/octet-stream")
			c.Header("Content-Disposition", attachmentName(path.Base(file)))
			c.Header("Content-Length", strconv.FormatInt(size, 10))
			c.Header("Cache-Control", "no-store")
			c.Status(http.StatusOK)
			return c.Writer
		})
		switch {
		case err != nil && !started:
			respondError(c, err)
		case err != nil:
			// 이미 보내기 시작해서 상태 코드를 바꿀 수 없다. (브라우저에는 내려받기 실패로 보인다)
			logger.Warnf("[REST] log download interrupted: %s %s, remote: %s, err: %v", id, file, c.ClientIP(), err)
		default:
			logger.Infof("[REST] log downloaded: %s %s, remote: %s", id, file, c.ClientIP())
		}
	}
}

// attachmentName 은 Content-Disposition 값이다. 영문 외 글자 · 공백이 있는 이름은 filename* 로 함께 보낸다.
func attachmentName(name string) string {
	fallback := []rune(name)
	for i, r := range fallback {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			fallback[i] = '_'
		}
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, string(fallback), url.PathEscape(name))
}

// GET /api/processes/:id/ini?path=/opt/app/conf/app.ini : INI 파일 패턴에 맞는 파일 내용과 hash
func handleReadINI(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		file, err := monitor.ReadINI(c.Request.Context(), c.Param("id"), c.Query("path"))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, file)
	}
}

// PUT /api/processes/:id/ini?path=/opt/app/conf/app.ini {"content": "...", "baseHash": "..."} : *.ini 파일 저장 ( 누가 했는지 로그에 남긴다 )
func handleWriteINI(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body request.WriteINI
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "본문 형식이 올바르지 않습니다: " + err.Error()})
			return
		}
		id, path := c.Param("id"), c.Query("path")
		file, err := monitor.WriteINI(c.Request.Context(), id, path, body.Content, body.BaseHash)
		if err != nil {
			logger.Warnf("[REST] ini write failed: %s %s, remote: %s, err: %v", id, path, c.ClientIP(), err)
			respondError(c, err)
			return
		}
		logger.Warnf("[REST] ini written: %s %s (%d bytes), remote: %s", id, path, len(body.Content), c.ClientIP())
		c.JSON(http.StatusOK, file)
	}
}

// PUT /api/processes/:id/watch {"autoRestart": true, "matchName": "java", "matchArgs": "...", "matchRegex": ""} : 모니터링 화면에서 실행 판단 조건 · 자동 재시작 변경
// 응답은 GET /api/config 와 같은 형식의 전체 설정이다.
func handleUpdateWatch(store *processes.Store, monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		var update processes.WatchUpdate
		if err := c.ShouldBindJSON(&update); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "본문 형식이 올바르지 않습니다: " + err.Error()})
			return
		}
		id := c.Param("id")
		config, err := store.UpdateWatch(id, update)
		if err != nil {
			respondError(c, err)
			return
		}
		logger.Warnf("[REST] watch updated: %s %+v, remote: %s", id, update, c.ClientIP())
		c.JSON(http.StatusOK, processes.Public(config))
	}
}

// GET /api/processes/:id/watch-test?name=java&args=app.jar | ?regex=... : 실행 판단 조건에 지금 맞는 프로세스 ( 저장 전 확인용 )
func handleWatchTest(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		instances, err := monitor.WatchTest(c.Request.Context(), c.Param("id"), c.Query("name"), c.Query("args"), c.Query("regex"))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"instances": instances})
	}
}

// POST /api/processes/:id/start|stop|restart : 프로세스 제어 ( 누가 했는지 로그에 남긴다 )
func handleControl(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, action := c.Param("id"), c.Param("action")
		logger.Warnf("[REST] process %s requested: %s, remote: %s", action, id, c.ClientIP())

		message, err := monitor.Control(c.Request.Context(), id, action)
		if err != nil {
			logger.Warnf("[REST] process %s failed: %s, err: %v", action, id, err)
			respondError(c, err)
			return
		}
		logger.Infof("[REST] process %s done: %s (%s)", action, id, message)
		c.JSON(http.StatusOK, gin.H{"message": message})
	}
}

// GET /api/servers/:id/browse?path=/home/ops/app : 서버의 폴더 목록 ( path 가 없으면 SSH 계정의 홈, 홈 밖은 거부 )
func handleBrowse(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		dir, err := monitor.BrowseRemote(c.Request.Context(), c.Param("id"), c.Query("path"))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, dir)
	}
}

// POST /api/servers/:id/update?path=/home/ops/app&kind=dir|file ( 본문: tar ) : 서버의 폴더 · 파일을 올린 내용으로 바꾼다.
// 기존 대상은 '<이름>.bak.<YYYYMMDD-HHmmss>' 로 남긴다. ( 누가 했는지 로그에 남긴다 )
func handleUpdate(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, target, kind, version := c.Param("id"), c.Query("path"), c.Query("kind"), c.Query("version")
		logger.Warnf("[REST] program update requested: %s %s -> %s (%s, %d bytes), remote: %s", id, target, version, kind, c.Request.ContentLength, c.ClientIP())

		result, err := monitor.UpdateRemote(c.Request.Context(), id, target, kind, version, processes.BrowserTar(c.Request.Body, c.Request.ContentLength))
		if err != nil {
			logger.Warnf("[REST] program update failed: %s %s, err: %v", id, target, err)
			// 다 받기 전에 실패해도 응답이 브라우저에 닿도록 남은 본문을 마저 읽는다.
			io.Copy(io.Discard, c.Request.Body)
			respondError(c, err)
			return
		}
		logger.Warnf("[REST] program updated: %s %s -> %s, previous moved to %s (%d files, %d bytes)", id, result.Path, result.Version, result.Backup, result.Files, result.Bytes)
		c.JSON(http.StatusOK, result)
	}
}

// GET /api/servers/:id/versions?path=/home/ops/app → {current, versions}: 지금 버전과 versions 폴더의 이전 버전들 ( 최근 수정 순 )
func handleListVersions(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		list, err := monitor.ListVersions(c.Request.Context(), c.Param("id"), c.Query("path"))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, list)
	}
}

// POST /api/servers/:id/switch-version {path, version}: 대상을 versions 폴더의 그 버전으로 바꾼다. ( 지금 것은 versions 로 옮긴다 )
func handleSwitchVersion(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body request.SwitchVersion
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "본문 형식이 올바르지 않습니다: " + err.Error()})
			return
		}
		id := c.Param("id")
		logger.Warnf("[REST] version switch requested: %s %s -> %s, remote: %s", id, body.Path, body.Version, c.ClientIP())
		result, err := monitor.SwitchVersion(c.Request.Context(), id, body.Path, body.Version)
		if err != nil {
			logger.Warnf("[REST] version switch failed: %s %s, err: %v", id, body.Path, err)
			respondError(c, err)
			return
		}
		logger.Warnf("[REST] version switched: %s %s -> %s, previous moved to %s", id, result.Path, result.Version, result.Backup)
		c.JSON(http.StatusOK, result)
	}
}

// GET /api/servers/:id/ps : 서버에서 지금 실행 중인 프로세스 ( 조건 창에서 골라 실행 판단 조건을 채운다 )
func handleRunningProcesses(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := monitor.RunningProcesses(c.Request.Context(), c.Param("id"))
		if err != nil {
			respondError(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"processes": rows})
	}
}

// POST /api/servers/:id/install?path=/home/ops/app&start=bin/start.sh&label=앱 ( 본문: tar ) : 새 폴더에 프로그램을 설치하고 프로세스로 등록한다.
// 대상이 이미 있으면 설치하지 않는다. *.sh 와 시작 파일에 실행 권한을 준다. ( 누가 했는지 로그에 남긴다 )
func handleInstall(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		req := processes.InstallRequest{Target: c.Query("path"), StartFile: c.Query("start"), Label: c.Query("label")}
		logger.Warnf("[REST] program install requested: %s %s (start %s, %d bytes), remote: %s", id, req.Target, req.StartFile, c.Request.ContentLength, c.ClientIP())

		result, err := monitor.InstallRemote(c.Request.Context(), id, req, processes.BrowserTar(c.Request.Body, c.Request.ContentLength))
		if err != nil {
			logger.Warnf("[REST] program install failed: %s %s, err: %v", id, req.Target, err)
			// 다 받기 전에 실패해도 응답이 브라우저에 닿도록 남은 본문을 마저 읽는다.
			io.Copy(io.Discard, c.Request.Body)
			respondError(c, err)
			return
		}
		logger.Warnf("[REST] program installed: %s %s -> process %s (%d files, %d bytes)", id, result.Path, result.ProcessID, result.Files, result.Bytes)
		c.JSON(http.StatusOK, result)
	}
}

// POST /api/uploads?name=myapp-1.2.tar.gz ( 본문: 압축 파일 ) : 압축 파일을 받아 두고 안의 목록을 돌려준다.
// 쓰지 않으면 1시간 뒤 지운다. 최대 크기는 env.ini [UPLOAD] MAX_MB.
func handleSaveUpload(uploads *processes.Uploads) gin.HandlerFunc {
	return func(c *gin.Context) {
		upload, err := uploads.Save(c.Query("name"), c.Request.Body)
		if err != nil {
			logger.Warnf("[REST] upload failed: %s, remote: %s, err: %v", c.Query("name"), c.ClientIP(), err)
			respondError(c, err)
			return
		}
		logger.Infof("[REST] upload saved: %s (%s, %d files), remote: %s", upload.Name, upload.ID, upload.Files, c.ClientIP())
		c.JSON(http.StatusOK, upload)
	}
}

// DELETE /api/uploads/:id : 받아 둔 압축 파일을 지운다. ( 창을 닫았을 때 )
func handleDeleteUpload(uploads *processes.Uploads) gin.HandlerFunc {
	return func(c *gin.Context) {
		uploads.Delete(c.Param("id"))
		c.Status(http.StatusNoContent)
	}
}

// POST /api/servers/:id/install-upload {"upload": "...", "path": "/home/ops/myapp", "start": "bin/start.sh", "label": "앱", "sub": "app"} : 받아 둔 압축 파일(sub 를 주면 그 안의 폴더)로 설치
func handleInstallUpload(monitor *processes.Monitor, uploads *processes.Uploads) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body request.InstallUpload
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "본문 형식이 올바르지 않습니다: " + err.Error()})
			return
		}
		upload, err := uploads.Get(body.Upload)
		if err != nil {
			respondError(c, err)
			return
		}
		id := c.Param("id")
		logger.Warnf("[REST] program install requested: %s %s from %s (start %s), remote: %s", id, body.Path, upload.Name, body.Start, c.ClientIP())
		req := processes.InstallRequest{Target: body.Path, StartFile: body.Start, Label: body.Label}
		src, err := upload.Source(body.Sub)
		if err != nil {
			respondError(c, err)
			return
		}
		result, err := monitor.InstallRemote(c.Request.Context(), id, req, src)
		if err != nil {
			logger.Warnf("[REST] program install failed: %s %s, err: %v", id, body.Path, err)
			respondError(c, err)
			return
		}
		uploads.Delete(upload.ID)
		logger.Warnf("[REST] program installed: %s %s -> process %s (%d files, %d bytes)", id, result.Path, result.ProcessID, result.Files, result.Bytes)
		c.JSON(http.StatusOK, result)
	}
}

// POST /api/servers/:id/update-upload {"upload": "...", "path": "/home/ops/myapp", "sub": "app"} : 받아 둔 압축 파일(sub 를 주면 그 안의 폴더)로 서버의 폴더를 바꾼다.
func handleUpdateUpload(monitor *processes.Monitor, uploads *processes.Uploads) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body request.UpdateUpload
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "본문 형식이 올바르지 않습니다: " + err.Error()})
			return
		}
		upload, err := uploads.Get(body.Upload)
		if err != nil {
			respondError(c, err)
			return
		}
		id := c.Param("id")
		src, err := upload.Source(body.Sub)
		if err != nil {
			respondError(c, err)
			return
		}
		logger.Warnf("[REST] program update requested: %s %s -> %s from %s/%s, remote: %s", id, body.Path, body.Version, upload.Name, body.Sub, c.ClientIP())
		result, err := monitor.UpdateRemote(c.Request.Context(), id, body.Path, processes.UpdateDir, body.Version, src)
		if err != nil {
			logger.Warnf("[REST] program update failed: %s %s, err: %v", id, body.Path, err)
			respondError(c, err)
			return
		}
		uploads.Delete(upload.ID)
		logger.Warnf("[REST] program updated: %s %s -> %s, previous moved to %s (%d files, %d bytes)", id, result.Path, result.Version, result.Backup, result.Files, result.Bytes)
		c.JSON(http.StatusOK, result)
	}
}
