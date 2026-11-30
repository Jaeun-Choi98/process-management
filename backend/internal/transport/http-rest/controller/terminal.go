package controller

import (
	"io"
	"net/http"
	"time"

	processes "pjt/internal/service/process-service"
	"pjt/internal/transport/http-rest/request"

	"github.com/Jaeun-Choi98/modules/logger"
	"github.com/gin-gonic/gin"
)

// POST /api/servers/:id/terminal {cols, rows} → {id}: 서버에 SSH 셸을 연다.
func handleOpenTerminal(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req request.TerminalSize
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "터미널 크기(cols, rows)가 필요합니다"})
			return
		}
		t, err := monitor.OpenTerminal(c.Param("id"), req.Cols, req.Rows)
		if err != nil {
			respondError(c, err)
			return
		}
		logger.Infof("[REST] terminal opened: %s (%s), remote: %s", t.ServerID, t.ID[:8], c.ClientIP())
		c.JSON(http.StatusOK, gin.H{"id": t.ID})
	}
}

// GET /api/terminals/:tid/output: 터미널 출력을 끝날 때까지 흘려보낸다. 이 요청이 끝나면(창을 닫음) 터미널도 닫힌다.
func handleTerminalOutput(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		t, err := monitor.Terminal(c.Param("tid"))
		if err != nil {
			respondError(c, err)
			return
		}
		// 서버의 ReadTimeout 이 지나면 연결 읽기 오류로 요청이 취소되므로, 오래 여는 이 요청만 읽기 기한을 없앤다.
		_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Time{})

		started := false
		err = t.Stream(c.Request.Context(), writerFunc(func(p []byte) (int, error) {
			if !started {
				started = true
				c.Header("Content-Type", "application/octet-stream")
				c.Header("Cache-Control", "no-store")
				c.Header("X-Accel-Buffering", "no")
				c.Status(http.StatusOK)
			}
			return c.Writer.Write(p)
		}), c.Writer.Flush)
		if err != nil && !started {
			respondError(c, err)
			return
		}
		logger.Infof("[REST] terminal closed: %s (%s), remote: %s", t.ServerID, t.ID[:8], c.ClientIP())
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// POST /api/terminals/:tid/input (application/octet-stream): 키 입력 · 붙여 넣기
func handleTerminalInput(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		t, err := monitor.Terminal(c.Param("tid"))
		if err != nil {
			respondError(c, err)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, processes.MaxTerminalInput))
		if err != nil {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "한 번에 보낼 수 있는 입력은 64KB 까지입니다"})
			return
		}
		if err := t.Input(data); err != nil {
			respondError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// POST /api/terminals/:tid/resize {cols, rows}
func handleTerminalResize(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req request.TerminalSize
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "터미널 크기(cols, rows)가 필요합니다"})
			return
		}
		t, err := monitor.Terminal(c.Param("tid"))
		if err == nil {
			err = t.Resize(req.Cols, req.Rows)
		}
		if err != nil {
			respondError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// DELETE /api/terminals/:tid: 터미널을 닫는다. (이미 닫혔으면 그대로 204)
func handleCloseTerminal(monitor *processes.Monitor) gin.HandlerFunc {
	return func(c *gin.Context) {
		if t, err := monitor.Terminal(c.Param("tid")); err == nil {
			t.Close()
		}
		c.Status(http.StatusNoContent)
	}
}
