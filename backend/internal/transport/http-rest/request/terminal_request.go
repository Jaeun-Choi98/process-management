package request

// TerminalSize 는 터미널 열기 · 크기 바꾸기 요청 본문이다. (글자 수 기준)
type TerminalSize struct {
	Cols int `json:"cols" binding:"required"`
	Rows int `json:"rows" binding:"required"`
}
